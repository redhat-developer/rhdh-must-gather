package collector

import (
	"context"
	"sync"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Cluster-wide listings that more than one consumer needs: namespace
// auto-detection (via Config.ResolveNamespaces) and the collectors that
// collect the same resources. A successful listing runs at most once per run
// — the first caller warms the cache, everyone else reuses it — so collectors
// and detection agree on what the cluster looked like, and the API server
// sees one list call instead of one per consumer. For Helm releases the Helm
// collector's successful cluster-wide listing is projected and cached
// directly (warmHelmReleaseRefs); when the collector did not run, listed only
// target namespaces, or failed, detection falls back to its own listing,
// which can observe different cluster state.
//
// Failures are NOT cached: the next consumer retries with its own context, so
// a transient API error degrades only the consumers that ran while it was
// down, not the whole run.
//
// The memos live on the per-run Config, so they never leak across runs or
// tests.

// helmManagedByLabel selects workloads managed by Helm.
const helmManagedByLabel = "app.kubernetes.io/managed-by=Helm"

// operatorDeploymentLabel selects the RHDH operator deployment.
const operatorDeploymentLabel = "app=rhdh-operator"

type memoList[T any] struct {
	mu    sync.Mutex
	done  bool
	items []T
}

// get returns the cached items, or runs list when no successful listing has
// happened yet. A failed listing is returned to the caller and not cached,
// leaving the next consumer free to retry it.
func (m *memoList[T]) get(ctx context.Context, list func(context.Context) ([]T, error)) ([]T, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return m.items, nil
	}
	items, err := list(ctx)
	if err != nil {
		return nil, err
	}
	m.items = items
	m.done = true
	return items, nil
}

// warm caches items projected from a listing a consumer already did, so the
// next consumer does not list again. Warming a memo that already holds a
// successful listing is a no-op: the first result wins.
func (m *memoList[T]) warm(items []T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.done {
		m.items = items
		m.done = true
	}
}

// clusterState caches the shared cluster-wide listings for one run.
type clusterState struct {
	helmReleaseRefs     memoList[helmReleaseRef]
	helmDeployments     memoList[appsv1.Deployment]
	operatorDeployments memoList[appsv1.Deployment]
	backstageCRs        memoList[unstructured.Unstructured]
}

// helmReleaseRef is the projection of an RHDH Helm release that namespace
// detection needs. Only these small refs are cached for the run: full release
// objects carry every release's chart, rendered manifest and values, so
// caching those would pin them in memory through the heavy collectors that
// follow. The Helm collector lists full releases on its own and drops them
// when it finishes.
type helmReleaseRef struct {
	namespace string
	chartName string
}

// rhdhHelmReleaseRefs returns the RHDH Helm releases as small refs, listing
// them across all namespaces at most once per run. The Helm collector warms
// the memo from its own successful cluster-wide listing (warmHelmReleaseRefs)
// so the run usually pays for one listing; when the collector did not run,
// listed only target namespaces, or failed, this issues an independent
// listing, which can observe different cluster state.
func (c *Config) rhdhHelmReleaseRefs(ctx context.Context, actionCfg *action.Configuration) ([]helmReleaseRef, error) {
	return c.cluster.helmReleaseRefs.get(ctx, func(ctx context.Context) ([]helmReleaseRef, error) {
		listAction := action.NewList(actionCfg)
		listAction.AllNamespaces = true
		releases, err := listAction.Run()
		if err != nil {
			return nil, err
		}
		return rhdhReleaseRefs(releases), nil
	})
}

// warmHelmReleaseRefs caches the refs of a cluster-wide listing the Helm
// collector already did, so namespace detection reuses it instead of issuing
// a second listing. Scoped listings must not warm the memo: they do not
// cover the cluster.
func (c *Config) warmHelmReleaseRefs(releases []release.Releaser) {
	c.cluster.helmReleaseRefs.warm(rhdhReleaseRefs(releases))
}

// rhdhReleaseRefs projects releases down to the small refs detection needs:
// namespace and chart name of RHDH releases only. Full release objects carry
// every release's chart, rendered manifest and values, so caching those would
// pin them in memory through the heavy collectors that follow.
func rhdhReleaseRefs(releases []release.Releaser) []helmReleaseRef {
	var refs []helmReleaseRef
	for _, rel := range releases {
		acc, aErr := release.NewAccessor(rel)
		if aErr != nil {
			continue
		}
		chartName := chartNameFromAccessor(acc)
		if isRHDHName(chartName) && !isMustGatherName(chartName) {
			refs = append(refs, helmReleaseRef{namespace: acc.Namespace(), chartName: chartName})
		}
	}
	return refs
}

// clusterHelmDeployments lists Helm-managed deployments across all
// namespaces, once per run. Shared by namespace auto-detection and the Helm
// collector's standalone-deployment phase.
func (c *Config) clusterHelmDeployments(ctx context.Context) ([]appsv1.Deployment, error) {
	return c.cluster.helmDeployments.get(ctx, func(ctx context.Context) ([]appsv1.Deployment, error) {
		list, err := c.Client.Clientset.AppsV1().Deployments("").List(ctx, metav1.ListOptions{
			LabelSelector: helmManagedByLabel,
		})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	})
}

// clusterOperatorDeployments lists RHDH operator deployments across all
// namespaces, once per run. Shared by namespace auto-detection and the
// operator collector.
func (c *Config) clusterOperatorDeployments(ctx context.Context) ([]appsv1.Deployment, error) {
	return c.cluster.operatorDeployments.get(ctx, func(ctx context.Context) ([]appsv1.Deployment, error) {
		list, err := c.Client.Clientset.AppsV1().Deployments("").List(ctx, metav1.ListOptions{
			LabelSelector: operatorDeploymentLabel,
		})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	})
}

// clusterBackstageCRs lists Backstage CRs across all namespaces, once per
// run. Shared by namespace auto-detection and the operator collector.
func (c *Config) clusterBackstageCRs(ctx context.Context, gvr schema.GroupVersionResource) ([]unstructured.Unstructured, error) {
	return c.cluster.backstageCRs.get(ctx, func(ctx context.Context) ([]unstructured.Unstructured, error) {
		list, err := c.Client.Dynamic.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	})
}

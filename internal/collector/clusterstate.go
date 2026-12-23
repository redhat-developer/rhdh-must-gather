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
// and detection always agree on what the cluster looked like, and the API
// server sees one list call instead of one per consumer.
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

// rhdhHelmReleaseRefs lists Helm releases across all namespaces once per run
// and projects the RHDH ones to small refs. Shared by every namespace
// resolution attempt.
func (c *Config) rhdhHelmReleaseRefs(ctx context.Context, actionCfg *action.Configuration) ([]helmReleaseRef, error) {
	return c.cluster.helmReleaseRefs.get(ctx, func(ctx context.Context) ([]helmReleaseRef, error) {
		listAction := action.NewList(actionCfg)
		listAction.AllNamespaces = true
		releases, err := listAction.Run()
		if err != nil {
			return nil, err
		}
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
		return refs, nil
	})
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

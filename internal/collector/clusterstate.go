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
// collect the same resources. Each listing runs at most once per run — the
// first caller warms the cache, everyone else reuses it — so collectors and
// detection always agree on what the cluster looked like, and the API server
// sees one list call instead of one per consumer.
//
// The memos live on the per-run Config, so they never leak across runs or
// tests. Errors are cached alongside the items: a failed listing degrades
// every consumer the same way, instead of the current caller winning.

// helmManagedByLabel selects workloads managed by Helm.
const helmManagedByLabel = "app.kubernetes.io/managed-by=Helm"

// operatorDeploymentLabel selects the RHDH operator deployment.
const operatorDeploymentLabel = "app=rhdh-operator"

type memoList[T any] struct {
	once  sync.Once
	items []T
	err   error
}

func (m *memoList[T]) get(ctx context.Context, list func(context.Context) ([]T, error)) ([]T, error) {
	m.once.Do(func() { m.items, m.err = list(ctx) })
	return m.items, m.err
}

// clusterState caches the shared cluster-wide listings for one run.
type clusterState struct {
	helmReleases        memoList[release.Releaser]
	helmDeployments     memoList[appsv1.Deployment]
	operatorDeployments memoList[appsv1.Deployment]
	backstageCRs        memoList[unstructured.Unstructured]
}

// allHelmReleases lists Helm releases across all namespaces using the given
// action configuration, once per run. Shared by namespace auto-detection and
// the Helm collector.
func (c *Config) allHelmReleases(ctx context.Context, actionCfg *action.Configuration) ([]release.Releaser, error) {
	return c.cluster.helmReleases.get(ctx, func(ctx context.Context) ([]release.Releaser, error) {
		listAction := action.NewList(actionCfg)
		listAction.AllNamespaces = true
		return listAction.Run()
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

package collector

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

// listScoped lists a resource cluster-wide, or in each target namespace when
// --namespaces is set. Per-namespace failures are logged and skipped so one
// bad namespace does not lose the others; a cluster-wide failure is returned
// to the caller.
func listScoped[T any](ctx context.Context, cfg *Config, resource string, listNS func(ctx context.Context, ns string) ([]T, error)) ([]T, error) {
	if namespaces := cfg.Namespaces(); namespaces != nil {
		var all []T
		for _, ns := range namespaces {
			items, err := listNS(ctx, ns)
			if err != nil {
				log.Warn("Failed to list %s in namespace %s: %v", resource, ns, err)
				continue
			}
			all = append(all, items...)
		}
		return all, nil
	}
	return listNS(ctx, "")
}

// listDynamic lists a resource via the dynamic client, scoped to the target
// namespaces like listScoped.
func listDynamic(ctx context.Context, cfg *Config, gvr schema.GroupVersionResource) ([]unstructured.Unstructured, error) {
	return listScoped(ctx, cfg, gvr.Resource, func(ctx context.Context, ns string) ([]unstructured.Unstructured, error) {
		list, err := cfg.Client.Dynamic.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	})
}

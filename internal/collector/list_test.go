package collector

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestListScoped_ClusterWide(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir()) // no target namespaces

	var listedNS []string
	items, err := listScoped(context.Background(), cfg, "widgets", func(_ context.Context, ns string) ([]string, error) {
		listedNS = append(listedNS, ns)
		return []string{"a", "b"}, nil
	})
	if err != nil {
		t.Fatalf("listScoped: %v", err)
	}
	if len(listedNS) != 1 || listedNS[0] != "" {
		t.Errorf("listed namespaces = %v, want one cluster-wide call with empty namespace", listedNS)
	}
	if len(items) != 2 || items[0] != "a" || items[1] != "b" {
		t.Errorf("items = %v, want [a b]", items)
	}
}

func TestListScoped_ClusterWideErrorPropagated(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())

	wantErr := errors.New("api down")
	_, err := listScoped(context.Background(), cfg, "widgets", func(context.Context, string) ([]string, error) {
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want %v", err, wantErr)
	}
}

func TestListScoped_TargetNamespacesAggregated(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.TargetNamespaces = []string{"ns1", "ns2"}

	var listedNS []string
	items, err := listScoped(context.Background(), cfg, "widgets", func(_ context.Context, ns string) ([]string, error) {
		listedNS = append(listedNS, ns)
		return []string{ns + "-item"}, nil
	})
	if err != nil {
		t.Fatalf("listScoped: %v", err)
	}
	if len(listedNS) != 2 || listedNS[0] != "ns1" || listedNS[1] != "ns2" {
		t.Errorf("listed namespaces = %v, want [ns1 ns2] in order", listedNS)
	}
	if len(items) != 2 || items[0] != "ns1-item" || items[1] != "ns2-item" {
		t.Errorf("items = %v, want [ns1-item ns2-item]", items)
	}
}

// TestListScoped_TargetNamespaceFailureSkipsAndContinues pins the degraded
// listing contract: one bad namespace warns and is skipped, the others still
// come back, and no error surfaces to the caller.
func TestListScoped_TargetNamespaceFailureSkipsAndContinues(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.TargetNamespaces = []string{"bad", "good"}

	items, err := listScoped(context.Background(), cfg, "widgets", func(_ context.Context, ns string) ([]string, error) {
		if ns == "bad" {
			return nil, errors.New("boom")
		}
		return []string{ns + "-item"}, nil
	})
	if err != nil {
		t.Fatalf("per-namespace failure must not surface as an error: %v", err)
	}
	if len(items) != 1 || items[0] != "good-item" {
		t.Errorf("items = %v, want [good-item]: a failed namespace must not lose the others", items)
	}
}

func TestListScoped_FailureWarns(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.TargetNamespaces = []string{"bad"}

	out := captureStderr(t, func() {
		_, err := listScoped(context.Background(), cfg, "widgets", func(context.Context, string) ([]string, error) {
			return nil, errors.New("boom")
		})
		if err != nil {
			t.Errorf("per-namespace failure must not surface as an error, got %v", err)
		}
	})

	if !strings.Contains(out, "Failed to list widgets in namespace bad") {
		t.Errorf("stderr = %q, want it to contain the skip warning", out)
	}
}

func TestListDynamic_ClusterWide(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "route.openshift.io", Version: "v1", Resource: "routes"}
	route1 := unstructuredRoute("route-1", "ns1")
	route2 := unstructuredRoute("route-2", "ns2")

	cfg := newTestConfig(t, t.TempDir(),
		withDynamicObjs(map[schema.GroupVersionResource]string{routeGVR: "RouteList"}, route1, route2),
	)

	items, err := listDynamic(context.Background(), cfg, routeGVR)
	if err != nil {
		t.Fatalf("listDynamic: %v", err)
	}
	if len(items) != 2 {
		t.Errorf("items = %d, want 2 cluster-wide routes", len(items))
	}
}

func TestListDynamic_TargetNamespaces(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "route.openshift.io", Version: "v1", Resource: "routes"}
	route1 := unstructuredRoute("route-1", "ns1")
	route2 := unstructuredRoute("route-2", "ns2")

	cfg := newTestConfig(t, t.TempDir(),
		withDynamicObjs(map[schema.GroupVersionResource]string{routeGVR: "RouteList"}, route1, route2),
	)
	cfg.TargetNamespaces = []string{"ns1"}

	items, err := listDynamic(context.Background(), cfg, routeGVR)
	if err != nil {
		t.Fatalf("listDynamic: %v", err)
	}
	if len(items) != 1 || items[0].GetName() != "route-1" {
		t.Errorf("items = %v, want only route-1 from ns1", items)
	}
}

func TestListDynamic_TargetNamespaceFailureSkipsAndContinues(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "route.openshift.io", Version: "v1", Resource: "routes"}
	route1 := unstructuredRoute("route-1", "ns1")
	route2 := unstructuredRoute("route-2", "ns2")

	cfg := newTestConfig(t, t.TempDir(),
		withDynamicObjs(map[schema.GroupVersionResource]string{routeGVR: "RouteList"}, route1, route2),
	)
	cfg.TargetNamespaces = []string{"bad", "ns2"}

	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "routes",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.GetNamespace() == "bad" {
				return true, nil, errors.New("boom")
			}
			return false, nil, nil
		})

	var items []unstructured.Unstructured
	var err error
	out := captureStderr(t, func() {
		items, err = listDynamic(context.Background(), cfg, routeGVR)
	})
	if err != nil {
		t.Fatalf("listDynamic: %v", err)
	}
	if len(items) != 1 || items[0].GetName() != "route-2" {
		t.Errorf("items = %v, want only route-2 from ns2", items)
	}
	if !strings.Contains(out, "Failed to list routes in namespace bad") {
		t.Errorf("stderr = %q, want it to contain the skip warning", out)
	}
}

func unstructuredRoute(name, ns string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "route.openshift.io/v1",
			"kind":       "Route",
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
		},
	}
}

// captureStderr redirects os.Stderr for the duration of fn and returns
// whatever was written. The log package writes to os.Stderr, so warnings
// fired after fn (up to the read below) are captured too.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("closing stderr pipe: %v", err)
	}
	os.Stderr = oldStderr

	var sb strings.Builder
	buf := make([]byte, 1024)
	for {
		n, err := r.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	_ = r.Close()
	return sb.String()
}

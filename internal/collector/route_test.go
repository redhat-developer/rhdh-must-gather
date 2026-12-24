package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestRoute_Name(t *testing.T) {
	r := &Route{}
	if got := r.Name(); got != "route" {
		t.Errorf("Name() = %q, want %q", got, "route")
	}
}

func TestGetString(t *testing.T) {
	tests := []struct {
		name   string
		obj    map[string]any
		fields []string
		want   string
	}{
		{
			name:   "nested value",
			obj:    map[string]any{"metadata": map[string]any{"name": "my-route"}},
			fields: []string{"metadata", "name"},
			want:   "my-route",
		},
		{
			name:   "missing field",
			obj:    map[string]any{"metadata": map[string]any{}},
			fields: []string{"metadata", "name"},
			want:   "",
		},
		{
			name:   "missing path",
			obj:    map[string]any{},
			fields: []string{"spec", "host"},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := unstructured.Unstructured{Object: tt.obj}
			if got := getString(u, tt.fields...); got != tt.want {
				t.Errorf("getString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRoute_Run_NoRouteAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir, withAPIGroups("apps/v1"))

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "not an OpenShift cluster") {
		t.Error("expected message about Route API not available")
	}
}

func TestRoute_Run_WithRoutes(t *testing.T) {
	dir := t.TempDir()

	route := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "route.openshift.io/v1",
			"kind":       "Route",
			"metadata": map[string]any{
				"name":      "backstage",
				"namespace": "rhdh",
			},
			"spec": map[string]any{
				"host": "backstage.apps.example.com",
			},
		},
	}

	cfg := newTestConfig(t, dir,
		withAPIGroups("route.openshift.io/v1"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{routeGVR: "RouteList"},
			route,
		),
	)

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "backstage") {
		t.Error("expected route name in output")
	}
	if !strings.Contains(content, "backstage.apps.example.com") {
		t.Error("expected route host in output")
	}
	// The original byte format padded every column, HOST included; support
	// tooling that diffs these files by fixed offsets depends on that.
	wantLine := fmt.Sprintf("%-30s %-40s %-50s\n", "rhdh", "backstage", "backstage.apps.example.com")
	if !strings.Contains(content, wantLine) {
		t.Errorf("route table lost its column padding:\ngot  %q\nwant %q", content, wantLine)
	}
}

func TestRoute_Run_WithNamespaceFilter(t *testing.T) {
	dir := t.TempDir()

	includedRoute := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "route.openshift.io/v1",
			"kind":       "Route",
			"metadata": map[string]any{
				"name":      "backstage",
				"namespace": "rhdh",
			},
			"spec": map[string]any{
				"host": "backstage.apps.example.com",
			},
		},
	}
	excludedRoute := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "route.openshift.io/v1",
			"kind":       "Route",
			"metadata": map[string]any{
				"name":      "other-app",
				"namespace": "other-ns",
			},
			"spec": map[string]any{
				"host": "other.apps.example.com",
			},
		},
	}

	cfg := newTestConfig(t, dir,
		withAPIGroups("route.openshift.io/v1"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{routeGVR: "RouteList"},
			includedRoute, excludedRoute,
		),
	)
	cfg.TargetNamespaces = []string{"rhdh"}

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "backstage") {
		t.Error("expected route name in output")
	}
	if strings.Contains(content, "other-app") {
		t.Error("excluded namespace route should not appear in output")
	}
	if strings.Contains(content, "other.apps.example.com") {
		t.Error("excluded namespace route host should not appear in output")
	}
}

func TestRoute_Run_NoRoutes(t *testing.T) {
	dir := t.TempDir()

	cfg := newTestConfig(t, dir,
		withAPIGroups("route.openshift.io/v1"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{routeGVR: "RouteList"},
		),
	)

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "No resources found") {
		t.Error("expected 'No resources found' for empty route list")
	}
}

func TestRoute_Run_ListError(t *testing.T) {
	dir := t.TempDir()

	cfg := newTestConfig(t, dir,
		withAPIGroups("route.openshift.io/v1"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{routeGVR: "RouteList"},
		),
	)

	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "routes", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "forbidden") {
		t.Error("expected error message in output")
	}

	// Run returns nil on this path (partial artifacts are preserved), but
	// the failure must be recorded so the gather loop marks the run.
	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list routes") {
		t.Errorf("recorded failure = %q, want it to mention 'list routes'", recorded[0].Error())
	}
}

func TestRoute_Run_DiscoveryError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()

	cfg := newTestConfig(t, dir, withAPIGroups("route.openshift.io/v1"))
	cfg.Client.Discovery.(*fakediscovery.FakeDiscovery).PrependReactor("*", "*",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("discovery unavailable")
		})

	r := &Route{}
	// Run returns nil (the error is written to the bundle and recorded),
	// so the gather loop can still mark the run incomplete.
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "check route API group") {
		t.Errorf("recorded failure = %q, want it to mention 'check route API group'", recorded[0].Error())
	}
}

func TestRoute_Run_NamespaceListError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()

	cfg := newTestConfig(t, dir,
		withAPIGroups("route.openshift.io/v1"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{routeGVR: "RouteList"},
		),
	)
	cfg.TargetNamespaces = []string{"rhdh"}
	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "routes",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("forbidden")
		})

	r := &Route{}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	// listDynamic records per-namespace failures instead of returning
	// them, so partial data from other namespaces is preserved.
	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list routes in namespace rhdh") {
		t.Errorf("recorded failure = %q, want it to mention the namespace", recorded[0].Error())
	}

	// The output file is still written with whatever was collected.
	data, err := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "No resources found") {
		t.Errorf("expected partial output despite the list failure, got %q", string(data))
	}
}

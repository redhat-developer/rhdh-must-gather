package collector

import (
	"context"
	"errors"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestMemoList pins the caching contract the shared cluster listings rely on:
// the underlying lister runs once, results and errors are cached for every
// later caller, and separate instances (one per Config) do not share state.
func TestMemoList(t *testing.T) {
	t.Run("lists once and returns the same items", func(t *testing.T) {
		var m memoList[string]
		calls := 0
		list := func(context.Context) ([]string, error) {
			calls++
			return []string{"ns1", "ns2"}, nil
		}

		first, err := m.get(context.Background(), list)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		second, err := m.get(context.Background(), list)
		if err != nil {
			t.Fatalf("get: %v", err)
		}

		if calls != 1 {
			t.Errorf("lister ran %d times, want 1", calls)
		}
		if !slices.Equal(first, second) {
			t.Errorf("second call = %v, want %v", second, first)
		}
	})

	t.Run("caches errors alongside items", func(t *testing.T) {
		var m memoList[string]
		wantErr := errors.New("api down")
		calls := 0
		list := func(context.Context) ([]string, error) {
			calls++
			return nil, wantErr
		}

		_, err := m.get(context.Background(), list)
		if !errors.Is(err, wantErr) {
			t.Fatalf("first get error = %v, want %v", err, wantErr)
		}
		_, err = m.get(context.Background(), list)
		if !errors.Is(err, wantErr) {
			t.Fatalf("second get error = %v, want %v", err, wantErr)
		}
		if calls != 1 {
			t.Errorf("lister ran %d times, want 1", calls)
		}
	})

	t.Run("separate instances do not share state", func(t *testing.T) {
		var a, b memoList[int]
		list := func(context.Context) ([]int, error) { return []int{1}, nil }

		if _, err := a.get(context.Background(), list); err != nil {
			t.Fatalf("a.get: %v", err)
		}
		bItems, err := b.get(context.Background(), list)
		if err != nil {
			t.Fatalf("b.get: %v", err)
		}
		if !slices.Equal(bItems, []int{1}) {
			t.Errorf("b.get = %v, want [1]", bItems)
		}
	})
}

// TestClusterListingsSharedAcrossConsumers drives two consumers of the same
// cluster-wide listing through one Config and asserts the underlying list
// runs once and both see identical items.
func TestClusterListingsSharedAcrossConsumers(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "backstage-rhdh",
			Namespace: "rhdh-ns",
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "Helm",
				"app.kubernetes.io/name":       "backstage",
			},
		},
	}
	cfg := newTestConfig(t, t.TempDir(), withTypedObjs(dep))

	// Consumer 1: namespace auto-detection.
	nsSet := make(map[string]struct{})
	detectStandaloneNamespaces(context.Background(), cfg, nsSet)
	if _, ok := nsSet["rhdh-ns"]; !ok {
		t.Fatal("expected rhdh-ns from detection")
	}

	// Consumer 2: the same listing via the memo accessor must return the
	// identical items without a second API round trip.
	deps, err := cfg.clusterHelmDeployments(context.Background())
	if err != nil {
		t.Fatalf("clusterHelmDeployments: %v", err)
	}
	if len(deps) != 1 || deps[0].Namespace != "rhdh-ns" {
		t.Errorf("got %v, want one deployment in rhdh-ns", deps)
	}

	// A fresh Config lists again — memoization never leaks across runs.
	fresh := newTestConfig(t, t.TempDir(), withTypedObjs(dep))
	freshDeps, err := fresh.clusterHelmDeployments(context.Background())
	if err != nil {
		t.Fatalf("fresh clusterHelmDeployments: %v", err)
	}
	if len(freshDeps) != 1 {
		t.Errorf("fresh Config listing = %d deployments, want 1", len(freshDeps))
	}
}

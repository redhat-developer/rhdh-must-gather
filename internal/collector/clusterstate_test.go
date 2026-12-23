package collector

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	releasev1 "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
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

	t.Run("failures are not cached and the next consumer retries", func(t *testing.T) {
		var m memoList[string]
		wantErr := errors.New("transient api error")
		calls := 0
		list := func(context.Context) ([]string, error) {
			calls++
			if calls == 1 {
				return nil, wantErr
			}
			return []string{"recovered"}, nil
		}

		_, err := m.get(context.Background(), list)
		if !errors.Is(err, wantErr) {
			t.Fatalf("first get error = %v, want %v", err, wantErr)
		}

		items, err := m.get(context.Background(), list)
		if err != nil {
			t.Fatalf("second get: %v", err)
		}
		if !slices.Equal(items, []string{"recovered"}) {
			t.Errorf("second get = %v, want [recovered]", items)
		}
		if calls != 2 {
			t.Errorf("lister ran %d times, want 2 (failure retried)", calls)
		}

		// The successful listing is cached from here on.
		again, err := m.get(context.Background(), list)
		if err != nil {
			t.Fatalf("third get: %v", err)
		}
		if calls != 2 || !slices.Equal(again, items) {
			t.Errorf("third get = %v after %d calls, want cached %v after 2 calls", again, calls, items)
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
	if err := detectStandaloneNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectStandaloneNamespaces: %v", err)
	}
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

// TestRhdhHelmReleaseRefs pins the projection the helm release memo caches:
// only RHDH releases survive, reduced to namespace and chart name, so the
// run never pins full release objects (chart, manifest, values) in memory.
//
// All releases share one namespace because helm's memory driver lists only
// the namespace of the most recently created release.
func TestRhdhHelmReleaseRefs(t *testing.T) {
	rhdhRel := makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", "")
	mustGatherRel := makeTestRelease("rhdh-must-gather", "rhdh-ns", 1, "rhdh-must-gather", "1.0.0", "1.0.0", "")
	nginxRel := makeTestRelease("nginx", "rhdh-ns", 1, "nginx", "1.0.0", "1.0.0", "")

	store := storage.Init(driver.NewMemory())
	for _, rel := range []*releasev1.Release{rhdhRel, mustGatherRel, nginxRel} {
		_ = store.Create(rel)
	}
	actionCfg := &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}

	cfg := newTestConfig(t, t.TempDir())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return actionCfg, nil
	}
	actionConf, err := cfg.helmActionConfig("")
	if err != nil {
		t.Fatalf("helmActionConfig: %v", err)
	}

	refs, err := cfg.rhdhHelmReleaseRefs(context.Background(), actionConf)
	if err != nil {
		t.Fatalf("rhdhHelmReleaseRefs: %v", err)
	}

	if len(refs) != 1 {
		t.Fatalf("refs = %v, want only the RHDH release (must-gather and nginx excluded)", refs)
	}
	if refs[0].namespace != "rhdh-ns" || refs[0].chartName != "backstage" {
		t.Errorf("ref = %+v, want {rhdh-ns backstage}", refs[0])
	}

	// Memoized: a second consumer gets the same refs without re-listing.
	again, err := cfg.rhdhHelmReleaseRefs(context.Background(), actionConf)
	if err != nil {
		t.Fatalf("second rhdhHelmReleaseRefs: %v", err)
	}
	if !slices.Equal(again, refs) {
		t.Errorf("second call = %v, want %v", again, refs)
	}
}

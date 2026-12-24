package collector

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/release"
	releasev1 "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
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

func TestMemoList_Warm(t *testing.T) {
	var m memoList[string]

	m.warm([]string{"shared"})

	// The warmed items are returned without running the lister.
	got, err := m.get(context.Background(), func(context.Context) ([]string, error) {
		return nil, errors.New("lister must not run")
	})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !slices.Equal(got, []string{"shared"}) {
		t.Errorf("get = %v, want the warmed [shared]", got)
	}

	// Warming again does not replace the first successful result.
	m.warm([]string{"other"})
	got, _ = m.get(context.Background(), func(context.Context) ([]string, error) {
		return nil, errors.New("lister must not run")
	})
	if !slices.Equal(got, []string{"shared"}) {
		t.Errorf("get = %v, want the first warmed [shared]", got)
	}
}

// TestRhdhReleaseRefs pins the projection: only RHDH releases survive, as
// namespace and chart name, and releases the accessor cannot wrap are
// skipped.
func TestRhdhReleaseRefs(t *testing.T) {
	rhdhRel := makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", "")
	mustGatherRel := makeTestRelease("rhdh-must-gather", "rhdh-ns", 1, "rhdh-must-gather", "1.0.0", "1.0.0", "")
	nginxRel := makeTestRelease("nginx", "rhdh-ns", 1, "nginx", "1.0.0", "1.0.0", "")

	refs := rhdhReleaseRefs([]release.Releaser{nil, rhdhRel, mustGatherRel, nginxRel})

	want := []helmReleaseRef{{namespace: "rhdh-ns", chartName: "backstage"}}
	if !slices.Equal(refs, want) {
		t.Errorf("refs = %v, want %v", refs, want)
	}
}

// TestRhdhHelmReleaseRefs_ListFailureNotCached pins the fallback semantics:
// a failed listing surfaces to the caller and is not cached, so a later
// consumer with a working configuration retries and succeeds.
func TestRhdhHelmReleaseRefs_ListFailureNotCached(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())

	_, err := cfg.rhdhHelmReleaseRefs(context.Background(), unreachableHelmConfig())
	if err == nil {
		t.Fatal("expected the listing failure to surface")
	}

	store := storage.Init(driver.NewMemory())
	_ = store.Create(makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", ""))
	good := &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}

	refs, err := cfg.rhdhHelmReleaseRefs(context.Background(), good)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(refs) != 1 || refs[0].namespace != "rhdh-ns" {
		t.Errorf("refs = %v, want [{rhdh-ns backstage}]", refs)
	}
}

// TestGatherNativeReleases_WarmsDetectionRefs pins the sharing between the
// Helm collector and namespace detection: after a successful cluster-wide
// listing, detection reuses the projected refs instead of listing again.
func TestGatherNativeReleases_WarmsDetectionRefs(t *testing.T) {
	dir := t.TempDir()
	store := storage.Init(driver.NewMemory())
	_ = store.Create(makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", ""))
	cfg := newTestConfig(t, dir)
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	h := &Helm{}
	helmDir := filepath.Join(dir, "helm")
	_ = os.MkdirAll(helmDir, 0o755)
	if count := h.gatherNativeReleases(context.Background(), cfg, helmDir, map[string]bool{}, map[string]bool{}); count != 1 {
		t.Fatalf("gatherNativeReleases count = %d, want 1", count)
	}

	// Detection must reuse the warmed refs: the factory now returns an
	// unreachable client, so a second listing would fail.
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return unreachableHelmConfig(), nil
	}
	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectHelmNamespaces: %v", err)
	}
	if _, ok := nsSet["rhdh-ns"]; !ok {
		t.Error("expected rhdh-ns to come from the warmed refs")
	}
}

// TestGatherNativeReleases_ScopedListingDoesNotWarm pins that a scoped
// (--namespaces) listing never warms the cluster-wide refs memo: detection
// still lists on its own.
func TestGatherNativeReleases_ScopedListingDoesNotWarm(t *testing.T) {
	dir := t.TempDir()
	store := storage.Init(driver.NewMemory())
	_ = store.Create(makeTestRelease("rhdh", "other-ns", 1, "backstage", "1.5.0", "1.4.0", ""))
	cfg := newTestConfig(t, dir)
	cfg.TargetNamespaces = []string{"rhdh-ns"}
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	h := &Helm{}
	helmDir := filepath.Join(dir, "helm")
	_ = os.MkdirAll(helmDir, 0o755)
	if count := h.gatherNativeReleases(context.Background(), cfg, helmDir, map[string]bool{}, map[string]bool{}); count != 0 {
		t.Fatalf("gatherNativeReleases count = %d, want 0 for filtered namespace", count)
	}

	// The memo was not warmed: detection still lists (and the unreachable
	// factory makes that visible as an error).
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return unreachableHelmConfig(), nil
	}
	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err == nil {
		t.Error("expected detection to list on its own after a scoped gather")
	}
}

// TestTargetedRunNeverListsClusterWide pins the RBAC-scoped contract: with
// --namespaces set, namespace resolution short-circuits to the targets and
// the collectors list only in the target namespaces — none of the shared
// cluster-wide listings in clusterstate.go ever runs. Every cluster-wide
// list attempt here fails like a namespace-scoped service account would, so
// the test also proves the run degrades instead of failing.
//
// Cluster-scoped resources that some collectors read regardless of
// --namespaces (CRDs, OLM objects, AdminNetworkPolicies) are expected to
// fail and be recorded; they are pre-existing behaviour and excluded from
// the assertion.
func TestTargetedRunNeverListsClusterWide(t *testing.T) {
	dir := t.TempDir()

	opDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rhdh-operator-controller",
			Namespace: "rhdh-ns",
			Labels:    map[string]string{"app": "rhdh-operator"},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"app": "rhdh-operator"},
			},
		},
	}
	appDep := rhdhDeployment("backstage-rhdh", "rhdh-ns")
	backstageGVR := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: "v1alpha5", Resource: "backstages",
	}
	crdGVR := schema.GroupVersionResource{
		Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions",
	}
	anpGVR := schema.GroupVersionResource{
		Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "adminnetworkpolicies",
	}
	cnpGVR := schema.GroupVersionResource{
		Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "clusternetworkpolicies",
	}
	cr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "rhdh.redhat.com/v1alpha5",
			"kind":       "Backstage",
			"metadata": map[string]any{
				"name":      "my-backstage",
				"namespace": "rhdh-ns",
			},
		},
	}

	cfg := newTestConfig(t, dir,
		withTypedObjs(opDep, appDep),
		withAPIGroups("rhdh.redhat.com/v1alpha5"),
		withDynamicObjs(map[schema.GroupVersionResource]string{
			backstageGVR: "BackstageList",
			crdGVR:       "CustomResourceDefinitionList",
			anpGVR:       "AdminNetworkPolicyList",
			cnpGVR:       "ClusterNetworkPolicyList",
		}, cr),
	)
	cfg.TargetNamespaces = []string{"rhdh-ns"}

	// A working Helm store with a release in the target namespace, so the
	// test exercises the native release path instead of silently failing
	// inside Helm and skipping it.
	store := storage.Init(driver.NewMemory())
	_ = store.Create(makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", ""))
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	// Simulate a namespace-scoped service account: any cluster-wide list is
	// forbidden. Resources the shared listings would use are tracked so the
	// test fails if the targeted path ever tries to escape its namespace.
	forbidden := "cluster-scoped list is forbidden"
	var clusterWide []string
	typedReactor := func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetNamespace() == "" {
			clusterWide = append(clusterWide, "deployments/statefulsets")
			return true, nil, errors.New(forbidden)
		}
		return false, nil, nil
	}
	cs := cfg.Client.Clientset.(*fakeclientset.Clientset)
	cs.PrependReactor("list", "deployments", typedReactor)
	cs.PrependReactor("list", "statefulsets", typedReactor)
	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "*",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			// Cluster-scoped resources that the operator and network-policy
			// collectors read by design (CRDs, AdminNetworkPolicies) are
			// pre-existing behaviour; only namespaced resources matter here.
			resource := action.(k8stesting.ListActionImpl).Resource.Resource
			namespaced := map[string]bool{"backstages": true}
			if action.GetNamespace() == "" && namespaced[resource] {
				clusterWide = append(clusterWide, resource)
				return true, nil, errors.New(forbidden)
			}
			if action.GetNamespace() == "" {
				// Cluster-scoped resource: fail it like RBAC would; the
				// collector must record and continue.
				return true, nil, errors.New(forbidden)
			}
			return false, nil, nil
		})

	// Resolution short-circuits to the targets without any detection.
	if got := cfg.ResolveNamespaces(context.Background()); !slices.Equal(got, []string{"rhdh-ns"}) {
		t.Fatalf("ResolveNamespaces = %v, want [rhdh-ns]", got)
	}

	for name, run := range map[string]func() error{
		"helm":           func() error { return (&Helm{}).Run(context.Background(), cfg) },
		"operator":       func() error { return (&Operator{}).Run(context.Background(), cfg) },
		"network-policy": func() error { return (&NetworkPolicies{}).Run(context.Background(), cfg) },
	} {
		if err := run(); err != nil {
			t.Errorf("%s collector failed under a namespace-scoped account: %v", name, err)
		}
	}

	// The native release path was exercised: the release in the target
	// namespace made it into the releases table.
	releasesTable := mustRead(t, filepath.Join(dir, "helm", "all-rhdh-releases.txt"))
	if !strings.Contains(releasesTable, "rhdh") {
		t.Errorf("native release path was not exercised: all-rhdh-releases.txt = %q", releasesTable)
	}

	// No cluster-wide release listing happened. gatherNativeReleases follows
	// its cluster-wide listing with warmHelmReleaseRefs (helm v4's
	// AllNamespaces flag is inert, so the warm is the observable fingerprint
	// of the cluster-wide branch), so a cold memo proves the targeted run
	// never took it.
	if cfg.cluster.helmReleaseRefs.done {
		t.Error("targeted run warmed the cluster-wide Helm release refs memo: " +
			"a cluster-wide release listing happened, which a namespace-scoped account would lose")
	}

	if len(clusterWide) > 0 {
		t.Errorf("targeted run attempted cluster-wide listings of %v; a namespace-scoped account would lose these", clusterWide)
	}
}

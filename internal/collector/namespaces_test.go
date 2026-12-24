package collector

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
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

func TestResolveNamespaces_Targeted(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.TargetNamespaces = []string{"ns1", "ns2"}

	namespaces := cfg.ResolveNamespaces(context.Background())

	if len(namespaces) != 2 || namespaces[0] != "ns1" || namespaces[1] != "ns2" {
		t.Errorf("got %v, want [ns1 ns2]", namespaces)
	}
}

func TestResolveNamespaces_AutoDetect(t *testing.T) {
	dir := t.TempDir()

	// Deployment with Helm label + RHDH name pattern → detectStandaloneNamespaces
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "backstage-rhdh",
			Namespace: "standalone-ns",
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "Helm",
				"app.kubernetes.io/name":       "backstage",
			},
		},
	}

	// Operator deployment → detectOperatorNamespaces
	operatorDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rhdh-operator-controller",
			Namespace: "operator-ns",
			Labels:    map[string]string{"app": "rhdh-operator"},
		},
	}

	// Backstage CR → detectCRNamespaces
	backstageGVR := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: "v1alpha5", Resource: "backstages",
	}
	cr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "rhdh.redhat.com/v1alpha5",
			"kind":       "Backstage",
			"metadata": map[string]any{
				"name":      "my-backstage",
				"namespace": "cr-ns",
			},
		},
	}

	cfg := newTestConfig(t, dir,
		withTypedObjs(dep, operatorDep),
		withAPIGroups("rhdh.redhat.com/v1alpha5"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{backstageGVR: "BackstageList"},
			cr,
		),
	)
	// Provide a Helm config that returns no releases to avoid REST config errors
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	namespaces := cfg.ResolveNamespaces(context.Background())

	nsMap := make(map[string]bool)
	for _, ns := range namespaces {
		nsMap[ns] = true
	}
	if !nsMap["standalone-ns"] {
		t.Error("expected standalone-ns from detectStandaloneNamespaces")
	}
	if !nsMap["operator-ns"] {
		t.Error("expected operator-ns from detectOperatorNamespaces")
	}
	if !nsMap["cr-ns"] {
		t.Error("expected cr-ns from detectCRNamespaces")
	}
}

func TestResolveNamespaces_NoDetections(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	// Provide Helm config factory to avoid REST config errors
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	namespaces := cfg.ResolveNamespaces(context.Background())

	if len(namespaces) != 0 {
		t.Errorf("expected empty, got %v", namespaces)
	}
}

// TestResolveNamespaces_Memoized pins the per-Config memoization: the
// orchestrator artifact appearing after the first resolution must not change
// the answer, because detection runs at most once per Config.
func TestResolveNamespaces_Memoized(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir)
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	first := cfg.ResolveNamespaces(context.Background())
	if len(first) != 0 {
		t.Fatalf("expected no namespaces on first resolve, got %v", first)
	}

	// The orchestrator collector's artifact showing up later must not alter
	// the already-memoized result.
	orchDir := filepath.Join(dir, "orchestrator")
	_ = os.MkdirAll(orchDir, 0o755)
	_ = os.WriteFile(filepath.Join(orchDir, "detected-namespaces.txt"), []byte("orch-ns\n"), 0o644)

	second := cfg.ResolveNamespaces(context.Background())
	if len(second) != 0 {
		t.Errorf("resolution should be memoized per Config, got %v", second)
	}

	// A fresh Config picks the artifact up as before — memoization does not
	// leak across runs.
	fresh := newTestConfig(t, dir)
	fresh.HelmConfigFactory = cfg.HelmConfigFactory
	if got := fresh.ResolveNamespaces(context.Background()); len(got) != 1 || got[0] != "orch-ns" {
		t.Errorf("fresh Config: got %v, want [orch-ns]", got)
	}
}

// TestResolveNamespaces_RetriesAfterTransientFailure pins the degraded
// resolution contract: a failed detection step leaves the result incomplete
// but un-memoized, so the next consumer retries and picks up whatever
// recovered. Successful listings stay memoized across attempts.
func TestResolveNamespaces_RetriesAfterTransientFailure(t *testing.T) {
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
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	var listCalls int32
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("list", "deployments",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			// The first cluster-wide deployments listing fails; the retry
			// succeeds. The operator listing (app=rhdh-operator selector) also
			// matches but only arrives after the standalone one.
			if action.GetNamespace() == "" && atomic.AddInt32(&listCalls, 1) == 1 {
				return true, nil, errors.New("transient api error")
			}
			return false, nil, nil
		})

	first := cfg.ResolveNamespaces(context.Background())
	if slices.Contains(first, "rhdh-ns") {
		t.Fatalf("first resolution = %v, want it to miss rhdh-ns while the listing is failing", first)
	}

	// The next consumer retries and recovers the namespace.
	second := cfg.ResolveNamespaces(context.Background())
	if !slices.Contains(second, "rhdh-ns") {
		t.Fatalf("second resolution = %v, want rhdh-ns after the transient failure cleared", second)
	}

	// The complete resolution is now memoized.
	third := cfg.ResolveNamespaces(context.Background())
	if !slices.Equal(third, second) {
		t.Errorf("third resolution = %v, want the memoized %v", third, second)
	}
}

func TestDetectHelmNamespaces_NoConfig(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.Client.Config = nil // no Helm configuration available
	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectHelmNamespaces: %v", err)
	}

	if len(nsSet) != 0 {
		t.Errorf("expected empty nsSet, got %v", nsSet)
	}
}

func TestDetectHelmNamespaces_WithRHDHRelease(t *testing.T) {
	rel := makeTestRelease("rhdh", "rhdh-ns", 1, "backstage", "1.5.0", "1.4.0", "")

	store := storage.Init(driver.NewMemory())
	_ = store.Create(rel)
	actionCfg := &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}

	cfg := newTestConfig(t, t.TempDir())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return actionCfg, nil
	}

	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectHelmNamespaces: %v", err)
	}

	if _, ok := nsSet["rhdh-ns"]; !ok {
		t.Error("expected rhdh-ns to be detected from RHDH Helm release")
	}
}

func TestDetectHelmNamespaces_NonRHDHRelease(t *testing.T) {
	rel := makeTestRelease("nginx", "default", 1, "nginx", "1.0.0", "1.0.0", "")

	store := storage.Init(driver.NewMemory())
	_ = store.Create(rel)
	actionCfg := &action.Configuration{Releases: store, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}

	cfg := newTestConfig(t, t.TempDir())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return actionCfg, nil
	}

	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectHelmNamespaces: %v", err)
	}

	if len(nsSet) != 0 {
		t.Errorf("expected empty nsSet for non-RHDH release, got %v", nsSet)
	}
}

func TestDetectStandaloneNamespaces(t *testing.T) {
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
	unrelatedDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "other-ns",
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "Helm",
				"app.kubernetes.io/name":       "nginx",
			},
		},
	}

	cfg := newTestConfig(t, t.TempDir(), withTypedObjs(dep, unrelatedDep))
	nsSet := make(map[string]struct{})
	if err := detectStandaloneNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectStandaloneNamespaces: %v", err)
	}

	if _, ok := nsSet["rhdh-ns"]; !ok {
		t.Error("expected rhdh-ns to be detected")
	}
	if _, ok := nsSet["other-ns"]; ok {
		t.Error("expected other-ns to not be detected")
	}
}

func TestDetectOperatorNamespaces_NoDeps(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	nsSet := make(map[string]struct{})
	if err := detectOperatorNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectOperatorNamespaces: %v", err)
	}

	if len(nsSet) != 0 {
		t.Errorf("expected no namespaces, got %v", nsSet)
	}
}

func TestDetectOperatorNamespaces(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rhdh-operator-controller",
			Namespace: "rhdh-operator",
			Labels:    map[string]string{"app": "rhdh-operator"},
		},
	}

	cfg := newTestConfig(t, t.TempDir(), withTypedObjs(dep))
	nsSet := make(map[string]struct{})
	if err := detectOperatorNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectOperatorNamespaces: %v", err)
	}

	if _, ok := nsSet["rhdh-operator"]; !ok {
		t.Error("expected rhdh-operator namespace to be detected")
	}
}

func TestDetectCRNamespaces_NoAPI(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir(), withAPIGroups("apps/v1"))
	nsSet := make(map[string]struct{})
	if err := detectCRNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectCRNamespaces: %v", err)
	}

	if len(nsSet) != 0 {
		t.Errorf("expected no namespaces when API not available, got %v", nsSet)
	}
}

func TestDetectCRNamespaces_NilDynamic(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.Client.Dynamic = nil
	nsSet := make(map[string]struct{})
	if err := detectCRNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectCRNamespaces: %v", err)
	}

	if len(nsSet) != 0 {
		t.Errorf("expected no namespaces when dynamic client is nil, got %v", nsSet)
	}
}

func TestDetectCRNamespaces(t *testing.T) {
	backstageGVR := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: "v1alpha5", Resource: "backstages",
	}
	cr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "rhdh.redhat.com/v1alpha5",
			"kind":       "Backstage",
			"metadata": map[string]any{
				"name":      "my-backstage",
				"namespace": "backstage-ns",
			},
		},
	}

	cfg := newTestConfig(t, t.TempDir(),
		withAPIGroups("rhdh.redhat.com/v1alpha5"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{backstageGVR: "BackstageList"},
			cr,
		),
	)
	nsSet := make(map[string]struct{})
	if err := detectCRNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Fatalf("detectCRNamespaces: %v", err)
	}

	if _, ok := nsSet["backstage-ns"]; !ok {
		t.Error("expected backstage-ns to be detected from CR")
	}
}

func TestAddOrchestratorNamespaces(t *testing.T) {
	dir := t.TempDir()
	orchDir := filepath.Join(dir, "orchestrator")
	_ = os.MkdirAll(orchDir, 0o755)
	// Blank lines are skipped while still counting as consumed input.
	_ = os.WriteFile(filepath.Join(orchDir, "detected-namespaces.txt"),
		[]byte("orch-ns1\n\n   \norch-ns2\n"), 0o644)

	cfg := &Config{BasePath: dir}
	nsSet := make(map[string]struct{})
	addOrchestratorNamespaces(cfg, nsSet)

	if _, ok := nsSet["orch-ns1"]; !ok {
		t.Error("expected orch-ns1")
	}
	if _, ok := nsSet["orch-ns2"]; !ok {
		t.Error("expected orch-ns2")
	}
	// Blank and whitespace-only lines must not create entries: pin the set
	// size and the absence of an empty-string namespace, so removing the
	// guard in addOrchestratorNamespaces fails here.
	if len(nsSet) != 2 {
		t.Errorf("nsSet = %v, want exactly orch-ns1 and orch-ns2", nsSet)
	}
	if _, ok := nsSet[""]; ok {
		t.Error("blank lines must not create an empty namespace entry")
	}
}

func TestAddOrchestratorNamespaces_NoFile(t *testing.T) {
	cfg := &Config{BasePath: t.TempDir()}
	nsSet := make(map[string]struct{})
	addOrchestratorNamespaces(cfg, nsSet)

	if len(nsSet) != 0 {
		t.Errorf("expected empty set when file doesn't exist, got %v", nsSet)
	}
}

// TestDetectHelmNamespaces_FactoryErrorIsNotDegraded pins the availability
// semantics: a Helm configuration that cannot be initialized is a normal
// cluster state, so detection reports no failure and adds nothing.
func TestDetectHelmNamespaces_FactoryErrorIsNotDegraded(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return nil, errors.New("helm not available")
	}

	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err != nil {
		t.Errorf("err = %v, want nil (unavailable is not degraded)", err)
	}
	if len(nsSet) != 0 {
		t.Errorf("nsSet = %v, want empty", nsSet)
	}
}

// TestDetectOperatorNamespaces_ListErrorIsDegraded pins the failure
// semantics: a failed operator listing is an error, so the resolution that
// consumes it is incomplete and retried rather than memoized.
func TestDetectOperatorNamespaces_ListErrorIsDegraded(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("list", "deployments",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("transient api error")
		})

	nsSet := make(map[string]struct{})
	if err := detectOperatorNamespaces(context.Background(), cfg, nsSet); err == nil {
		t.Error("expected the listing error to surface for retry")
	}
}

// TestResolveNamespaces_RetriesAfterDiscoveryFailure pins the
// transient-discovery contract: a failed discovery request degrades the
// resolution instead of being mistaken for an absent API group, and the next
// consumer retries it once discovery recovers.
func TestResolveNamespaces_RetriesAfterDiscoveryFailure(t *testing.T) {
	dir := t.TempDir()

	backstageGVR := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: "v1alpha5", Resource: "backstages",
	}
	cr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "rhdh.redhat.com/v1alpha5",
			"kind":       "Backstage",
			"metadata": map[string]any{
				"name":      "my-backstage",
				"namespace": "cr-ns",
			},
		},
	}

	cfg := newTestConfig(t, dir,
		withAPIGroups("rhdh.redhat.com/v1alpha5"),
		withDynamicObjs(
			map[schema.GroupVersionResource]string{backstageGVR: "BackstageList"},
			cr,
		),
	)
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}
	var discoveryCalls int32
	cfg.Client.Discovery = &flakyDiscovery{DiscoveryInterface: cfg.Client.Discovery, calls: &discoveryCalls}

	first := cfg.ResolveNamespaces(context.Background())
	if slices.Contains(first, "cr-ns") {
		t.Fatalf("first resolution = %v, want it to miss cr-ns while discovery is down", first)
	}

	// Discovery recovered: the next consumer retries and finds the CR
	// namespace.
	second := cfg.ResolveNamespaces(context.Background())
	if !slices.Contains(second, "cr-ns") {
		t.Fatalf("second resolution = %v, want cr-ns after discovery recovered", second)
	}
}

// TestDetectHelmNamespaces_DegradedOnListingFailure pins that a failed Helm
// listing is an error, so the resolution that consumes it is retried rather
// than memoized.
func TestDetectHelmNamespaces_DegradedOnListingFailure(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.HelmConfigFactory = func(string) (*action.Configuration, error) {
		return unreachableHelmConfig(), nil
	}

	nsSet := make(map[string]struct{})
	if err := detectHelmNamespaces(context.Background(), cfg, nsSet); err == nil {
		t.Error("expected the listing failure to surface for retry")
	}
}

// TestDetectCRNamespaces_ListErrorIsDegraded pins the failure semantics
// behind the API-group distinction: with the group present, a failed Backstage
// CR listing is an error, so the resolution that consumes it is retried
// rather than memoized.
func TestDetectCRNamespaces_ListErrorIsDegraded(t *testing.T) {
	backstageGVR := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: "v1alpha5", Resource: "backstages",
	}
	cfg := newTestConfig(t, t.TempDir(),
		withAPIGroups("rhdh.redhat.com/v1alpha5"),
		withDynamicObjs(map[schema.GroupVersionResource]string{backstageGVR: "BackstageList"}),
	)
	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "backstages",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("cr listing forbidden")
		})

	nsSet := make(map[string]struct{})
	if err := detectCRNamespaces(context.Background(), cfg, nsSet); err == nil {
		t.Error("expected the CR listing failure to surface for retry")
	}
}

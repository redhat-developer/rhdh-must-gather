package collector

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestMatchesAnyPattern(t *testing.T) {
	patterns := []string{"backstage", "rhdh", "developer-hub"}

	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{"backstage prefix", "backstage-chart-1.0", true},
		{"rhdh case insensitive", "RHDH-Helm", true},
		{"developer-hub prefix", "developer-hub-app", true},
		{"unrelated", "postgres", false},
		{"empty string", "", false},
		{"capitalized", "Backstage", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchesAnyPattern(tt.value, patterns); got != tt.want {
				t.Errorf("matchesAnyPattern(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestContainsImagePattern(t *testing.T) {
	patterns := []string{"quay.io/rhdh", "registry.redhat.io/rhdh", "ghcr.io/backstage/backstage"}

	tests := []struct {
		name       string
		containers []corev1.Container
		want       bool
	}{
		{
			name:       "matching image",
			containers: []corev1.Container{{Image: "quay.io/rhdh/rhdh-hub-rhel9:1.5"}},
			want:       true,
		},
		{
			name:       "no match",
			containers: []corev1.Container{{Image: "postgres:15"}},
			want:       false,
		},
		{
			name:       "empty containers",
			containers: nil,
			want:       false,
		},
		{
			name: "multiple containers one match",
			containers: []corev1.Container{
				{Image: "postgres:15"},
				{Image: "ghcr.io/backstage/backstage:latest"},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containsImagePattern(tt.containers, patterns); got != tt.want {
				t.Errorf("containsImagePattern() = %v, want %v", got, tt.want)
			}
		})
	}
}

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

func TestDetectHelmNamespaces_NoConfig(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	nsSet := make(map[string]struct{})

	// With a fake rest.Config, newHelmActionConfig fails gracefully
	detectHelmNamespaces(context.Background(), cfg, nsSet)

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
	detectHelmNamespaces(context.Background(), cfg, nsSet)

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
	detectHelmNamespaces(context.Background(), cfg, nsSet)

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
	detectStandaloneNamespaces(context.Background(), cfg, nsSet)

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
	detectOperatorNamespaces(context.Background(), cfg, nsSet)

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
	detectOperatorNamespaces(context.Background(), cfg, nsSet)

	if _, ok := nsSet["rhdh-operator"]; !ok {
		t.Error("expected rhdh-operator namespace to be detected")
	}
}

func TestDetectCRNamespaces_NoAPI(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir(), withAPIGroups("apps/v1"))
	nsSet := make(map[string]struct{})
	detectCRNamespaces(context.Background(), cfg, nsSet)

	if len(nsSet) != 0 {
		t.Errorf("expected no namespaces when API not available, got %v", nsSet)
	}
}

func TestDetectCRNamespaces_NilDynamic(t *testing.T) {
	cfg := newTestConfig(t, t.TempDir())
	cfg.Client.Dynamic = nil
	nsSet := make(map[string]struct{})
	detectCRNamespaces(context.Background(), cfg, nsSet)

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
	detectCRNamespaces(context.Background(), cfg, nsSet)

	if _, ok := nsSet["backstage-ns"]; !ok {
		t.Error("expected backstage-ns to be detected from CR")
	}
}

func TestAddOrchestratorNamespaces(t *testing.T) {
	dir := t.TempDir()
	orchDir := filepath.Join(dir, "orchestrator")
	_ = os.MkdirAll(orchDir, 0o755)
	_ = os.WriteFile(filepath.Join(orchDir, "detected-namespaces.txt"),
		[]byte("orch-ns1\norch-ns2\n"), 0o644)

	cfg := &Config{BasePath: dir}
	nsSet := make(map[string]struct{})
	addOrchestratorNamespaces(cfg, nsSet)

	if _, ok := nsSet["orch-ns1"]; !ok {
		t.Error("expected orch-ns1")
	}
	if _, ok := nsSet["orch-ns2"]; !ok {
		t.Error("expected orch-ns2")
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

package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/redhat-developer/rhdh-must-gather/internal/kube"
)

func TestNetworkPoliciesName(t *testing.T) {
	n := &NetworkPolicies{}
	if got := n.Name(); got != "network-policies" {
		t.Errorf("Name() = %q, want network-policies", got)
	}
}

func npTestConfig(t *testing.T, basePath string, objs ...runtime.Object) *Config {
	t.Helper()
	return &Config{
		BasePath:    basePath,
		Interrupted: new(atomic.Bool),
		Client: &kube.Client{
			Clientset: fakeclientset.NewSimpleClientset(objs...),
		},
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func TestCollectNamespace_PodAndServiceListErrors_RecordsFailures(t *testing.T) {
	dir := t.TempDir()
	cfg := npTestConfig(t, dir,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
	)
	cs := cfg.Client.Clientset.(*fakeclientset.Clientset)
	cs.PrependReactor("list", "pods",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("forbidden")
		})
	cs.PrependReactor("list", "services",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("forbidden")
		})

	n := &NetworkPolicies{}
	outDir := filepath.Join(dir, "network-policies")
	_ = os.MkdirAll(outDir, 0o755)
	n.collectNamespace(context.Background(), cfg, outDir, "ns1")

	recorded := cfg.DrainFailures()
	if len(recorded) != 2 {
		t.Fatalf("expected 2 recorded failures (pods + services), got %d: %v", len(recorded), recorded)
	}
	if !strings.Contains(recorded[0].Error(), "Pod labels in ns1") {
		t.Errorf("recorded failure = %q, want it to mention 'Pod labels in ns1'", recorded[0].Error())
	}
	if !strings.Contains(recorded[1].Error(), "Services (ports) in ns1") {
		t.Errorf("recorded failure = %q, want it to mention 'Services (ports) in ns1'", recorded[1].Error())
	}
}

func TestCollectPeerNamespaces_GetError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := npTestConfig(t, dir)
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("get", "namespaces",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			// Not a NotFound error: every peer lookup is a real failure.
			return true, nil, fmt.Errorf("forbidden")
		})

	n := &NetworkPolicies{}
	outDir := filepath.Join(dir, "network-policies")
	_ = os.MkdirAll(outDir, 0o755)
	n.collectPeerNamespaces(context.Background(), cfg, outDir)

	recorded := cfg.DrainFailures()
	if len(recorded) == 0 {
		t.Fatal("expected recorded failures for peer namespace lookups")
	}
	if !strings.Contains(recorded[0].Error(), "Peer namespaces") {
		t.Errorf("recorded failure = %q, want it to mention 'Peer namespaces'", recorded[0].Error())
	}
}

func TestCollectClusterPolicies_ListError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir,
		withDynamicObjs(
			map[schema.GroupVersionResource]string{
				{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "adminnetworkpolicies"}:   "AdminNetworkPolicyList",
				{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "clusternetworkpolicies"}: "ClusterNetworkPolicyList",
			},
		),
	)
	cfg.Client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "*",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("forbidden")
		})

	n := &NetworkPolicies{}
	outDir := filepath.Join(dir, "network-policies")
	_ = os.MkdirAll(outDir, 0o755)
	n.collectClusterPolicies(context.Background(), cfg, outDir)

	recorded := cfg.DrainFailures()
	if len(recorded) != 2 {
		t.Fatalf("expected 2 recorded failures (admin + cluster policies), got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list adminnetworkpolicies") {
		t.Errorf("recorded failure = %q, want it to mention 'list adminnetworkpolicies'", recorded[0].Error())
	}
	if !strings.Contains(recorded[1].Error(), "list clusternetworkpolicies") {
		t.Errorf("recorded failure = %q, want it to mention 'list clusternetworkpolicies'", recorded[1].Error())
	}
}

func TestNetworkPolicies_TargetedNamespacesCollectFiles(t *testing.T) {
	dir := t.TempDir()
	ns := "rhdh-prod"
	cfg := npTestConfig(t, dir,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{"kubernetes.io/metadata.name": ns},
		}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name:      "backstage",
			Namespace: ns,
			Labels:    map[string]string{"app.kubernetes.io/name": "developer-hub"},
		}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name:      "backstage",
			Namespace: ns,
		}},
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "allow-https", Namespace: ns},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "developer-hub"}},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			},
		},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "openshift-monitoring"}},
	)
	cfg.TargetNamespaces = []string{ns}

	if err := (&NetworkPolicies{}).Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	nsDir := filepath.Join(dir, "network-policies", "ns="+ns)
	for _, name := range []string{
		"networkpolicies.yaml",
		"networkpolicies.json",
		"networkpolicies.txt",
		"networkpolicies.labels.txt",
		"networkpolicies.describe.txt",
		"namespace.yaml",
		"pods-show-labels.txt",
		"services.yaml",
	} {
		path := filepath.Join(nsDir, name)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}

	summary := mustRead(t, filepath.Join(dir, "network-policies", "summary.txt"))
	if !strings.Contains(summary, ns) {
		t.Errorf("summary missing namespace %q", ns)
	}
	if !strings.Contains(summary, "redhat-developer-hub") {
		t.Error("summary should mention the Helm chart default name")
	}
	if !strings.Contains(summary, "How to troubleshoot") {
		t.Error("summary missing troubleshooting section")
	}
	if !strings.Contains(summary, "allow-https") {
		t.Error("summary missing policy name")
	}

	detected := mustRead(t, filepath.Join(dir, "network-policies", "detected-namespaces.txt"))
	if !strings.Contains(detected, ns) {
		t.Errorf("detected-namespaces.txt missing %q", ns)
	}

	if _, err := os.Stat(filepath.Join(dir, "network-policies", "peer-namespaces", "openshift-monitoring.yaml")); err != nil {
		t.Errorf("missing peer namespace file: %v", err)
	}
}

func TestNetworkPolicies_TargetedIgnoresOrchestrator(t *testing.T) {
	dir := t.TempDir()
	orchDir := filepath.Join(dir, "orchestrator")
	if err := os.MkdirAll(orchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orchDir, "detected-namespaces.txt"), []byte("knative-serving\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := npTestConfig(t, dir)
	cfg.TargetNamespaces = []string{"rhdh-prod", "rhdh-staging"}

	if err := (&NetworkPolicies{}).Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	detected := mustRead(t, filepath.Join(dir, "network-policies", "detected-namespaces.txt"))
	if !strings.Contains(detected, "rhdh-prod") || !strings.Contains(detected, "rhdh-staging") {
		t.Errorf("detected-namespaces.txt missing targets: %q", detected)
	}
	if strings.Contains(detected, "knative-serving") {
		t.Error("targeted run should not add orchestrator namespaces")
	}
}

func TestNetworkPolicies_AutoDetectEmpty(t *testing.T) {
	dir := t.TempDir()
	cfg := npTestConfig(t, dir)

	if err := (&NetworkPolicies{}).Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "network-policies", "no-namespaces.txt")); err != nil {
		t.Fatalf("expected no-namespaces.txt: %v", err)
	}
	// The empty case still produces the artifacts a connectivity
	// investigation needs: peer namespaces and the troubleshooting summary.
	if _, err := os.Stat(filepath.Join(dir, "network-policies", "peer-namespaces")); err != nil {
		t.Errorf("expected peer-namespaces/ in the empty case: %v", err)
	}
	summary := mustRead(t, filepath.Join(dir, "network-policies", "summary.txt"))
	if !strings.Contains(summary, "RHDH namespaces collected:") {
		t.Errorf("summary.txt = %q, want it to contain the summary header", summary)
	}
}

func TestNetworkPolicies_AutoDetectMergesOrchestrator(t *testing.T) {
	dir := t.TempDir()
	orchDir := filepath.Join(dir, "orchestrator")
	if err := os.MkdirAll(orchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orchDir, "detected-namespaces.txt"), []byte("knative-serving\n  knative-serving\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := npTestConfig(t, dir)
	if err := (&NetworkPolicies{}).Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	detected := mustRead(t, filepath.Join(dir, "network-policies", "detected-namespaces.txt"))
	if !strings.Contains(detected, "knative-serving") {
		t.Errorf("expected orchestrator namespace, got %q", detected)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(detected), "\n") {
		if strings.TrimSpace(line) == "knative-serving" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("knative-serving appeared %d times, want 1", count)
	}
}

func TestNetworkPolicies_ListErrorStillCollectsNamespaceDiagnostics(t *testing.T) {
	dir := t.TempDir()
	ns := "rhdh-prod"
	cs := fakeclientset.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "backstage", Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/name": "developer-hub"},
		}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backstage", Namespace: ns}},
	)
	cs.PrependReactor("list", "networkpolicies", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})
	cfg := &Config{
		BasePath:         dir,
		Interrupted:      new(atomic.Bool),
		TargetNamespaces: []string{ns},
		Client:           &kube.Client{Clientset: cs},
	}

	if err := (&NetworkPolicies{}).Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	nsDir := filepath.Join(dir, "network-policies", "ns="+ns)
	npYAML := mustRead(t, filepath.Join(nsDir, "networkpolicies.yaml"))
	if !strings.Contains(npYAML, "forbidden") {
		t.Errorf("networkpolicies.yaml should be a list error, got %q", npYAML)
	}
	for _, name := range []string{"namespace.yaml", "pods-show-labels.txt", "services.yaml"} {
		if _, err := os.Stat(filepath.Join(nsDir, name)); err != nil {
			t.Errorf("missing %s after list error: %v", name, err)
		}
	}
	summary := mustRead(t, filepath.Join(dir, "network-policies", "summary.txt"))
	if !strings.Contains(summary, "unavailable") {
		t.Errorf("summary should mark list failure, got %q", summary)
	}
	if strings.Contains(summary, "NetworkPolicy count: 0") {
		t.Error("summary must not treat a failed list as zero policies")
	}
}

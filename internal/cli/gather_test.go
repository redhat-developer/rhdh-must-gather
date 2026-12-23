package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/redhat-developer/rhdh-must-gather/internal/collector"
	"github.com/redhat-developer/rhdh-must-gather/internal/kube"
	"github.com/redhat-developer/rhdh-must-gather/internal/sanitize"
)

func TestGetEnvDefault(t *testing.T) {
	t.Run("returns env value when set", func(t *testing.T) {
		t.Setenv("TEST_GET_ENV_DEFAULT", "custom")
		if got := getEnvDefault("TEST_GET_ENV_DEFAULT", "fallback"); got != "custom" {
			t.Errorf("getEnvDefault() = %q, want %q", got, "custom")
		}
	})

	t.Run("returns fallback when unset", func(t *testing.T) {
		t.Setenv("TEST_GET_ENV_DEFAULT", "")
		if got := getEnvDefault("TEST_GET_ENV_DEFAULT", "fallback"); got != "fallback" {
			t.Errorf("getEnvDefault() = %q, want %q", got, "fallback")
		}
	})
}

func TestResolveSince_CLIFlagPrecedence(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "10h")
	t.Setenv("MUST_GATHER_SINCE_TIME", "2024-01-01T00:00:00Z")

	d, st := resolveSince(&gatherOptions{since: "5m"})
	if d != 5*time.Minute {
		t.Errorf("since = %v, want 5m", d)
	}
	if st != "" {
		t.Errorf("sinceTime = %q, want empty (CLI flag group takes precedence)", st)
	}
}

func TestResolveSince_CLISinceTimePrecedence(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "10h")

	d, st := resolveSince(&gatherOptions{sinceTime: "2024-06-15T12:00:00Z"})
	if d != 0 {
		t.Errorf("since = %v, want 0", d)
	}
	if st != "2024-06-15T12:00:00Z" {
		t.Errorf("sinceTime = %q, want 2024-06-15T12:00:00Z", st)
	}
}

func TestResolveSince_EnvFallback(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "2h")
	t.Setenv("MUST_GATHER_SINCE_TIME", "")

	d, st := resolveSince(&gatherOptions{})
	if d != 2*time.Hour {
		t.Errorf("since = %v, want 2h", d)
	}
	if st != "" {
		t.Errorf("sinceTime = %q, want empty", st)
	}
}

func TestResolveSince_EnvSinceTimeFallback(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "")
	t.Setenv("MUST_GATHER_SINCE_TIME", "2024-01-01T00:00:00Z")

	d, st := resolveSince(&gatherOptions{})
	if d != 0 {
		t.Errorf("since = %v, want 0", d)
	}
	if st != "2024-01-01T00:00:00Z" {
		t.Errorf("sinceTime = %q, want 2024-01-01T00:00:00Z", st)
	}
}

func TestResolveSince_BothEnvVarsConflict(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "1h")
	t.Setenv("MUST_GATHER_SINCE_TIME", "2024-01-01T00:00:00Z")

	d, st := resolveSince(&gatherOptions{})
	if d != time.Hour {
		t.Errorf("since = %v, want 1h (should win over since-time)", d)
	}
	if st != "" {
		t.Errorf("sinceTime = %q, want empty (since should take precedence)", st)
	}
}

func TestResolveSince_InvalidEnvIgnored(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "not-a-duration")
	t.Setenv("MUST_GATHER_SINCE_TIME", "")

	d, st := resolveSince(&gatherOptions{})
	if d != 0 {
		t.Errorf("since = %v, want 0 (invalid should be ignored)", d)
	}
	if st != "" {
		t.Errorf("sinceTime = %q, want empty", st)
	}
}

func TestResolveSince_NegativeDurationIgnored(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "-1h")
	t.Setenv("MUST_GATHER_SINCE_TIME", "")

	d, _ := resolveSince(&gatherOptions{})
	if d != 0 {
		t.Errorf("since = %v, want 0 (negative should be ignored)", d)
	}
}

func TestResolveSince_SubSecondIgnored(t *testing.T) {
	t.Setenv("MUST_GATHER_SINCE", "500ms")
	t.Setenv("MUST_GATHER_SINCE_TIME", "")

	d, _ := resolveSince(&gatherOptions{})
	if d != 0 {
		t.Errorf("since = %v, want 0 (sub-second should be ignored)", d)
	}
}

func TestResolveNamespaces_CLIFlag(t *testing.T) {
	t.Setenv("RHDH_TARGET_NAMESPACES", "env-ns")
	got := resolveNamespaces(&gatherOptions{namespaces: "ns1,ns2"})
	if len(got) != 2 || got[0] != "ns1" || got[1] != "ns2" {
		t.Errorf("resolveNamespaces() = %v, want [ns1 ns2]", got)
	}
}

func TestResolveNamespaces_EnvFallback(t *testing.T) {
	t.Setenv("RHDH_TARGET_NAMESPACES", "env-ns1, env-ns2")
	got := resolveNamespaces(&gatherOptions{})
	if len(got) != 2 || got[0] != "env-ns1" || got[1] != "env-ns2" {
		t.Errorf("resolveNamespaces() = %v, want [env-ns1 env-ns2]", got)
	}
}

func TestResolveNamespaces_Empty(t *testing.T) {
	t.Setenv("RHDH_TARGET_NAMESPACES", "")
	got := resolveNamespaces(&gatherOptions{})
	if got != nil {
		t.Errorf("resolveNamespaces() = %v, want nil", got)
	}
}

func TestResolveHeapDumpMethod_CLIExplicit(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_METHOD", "sigusr2")
	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{"--heap-dump-method", "inspector"})
	got, err := resolveHeapDumpMethod(cmd, &gatherOptions{heapDumpMethod: "inspector"})
	if err != nil {
		t.Fatalf("resolveHeapDumpMethod() unexpected error: %v", err)
	}
	if got != "inspector" {
		t.Errorf("resolveHeapDumpMethod() = %q, want inspector (CLI explicit)", got)
	}
}

func TestResolveHeapDumpMethod_EnvFallback(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_METHOD", "sigusr2")
	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})
	got, err := resolveHeapDumpMethod(cmd, &gatherOptions{heapDumpMethod: "inspector"})
	if err != nil {
		t.Fatalf("resolveHeapDumpMethod() unexpected error: %v", err)
	}
	if got != "sigusr2" {
		t.Errorf("resolveHeapDumpMethod() = %q, want sigusr2 (env fallback)", got)
	}
}

func TestResolveHeapDumpMethod_Default(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_METHOD", "")
	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})
	got, err := resolveHeapDumpMethod(cmd, &gatherOptions{heapDumpMethod: "inspector"})
	if err != nil {
		t.Fatalf("resolveHeapDumpMethod() unexpected error: %v", err)
	}
	if got != "inspector" {
		t.Errorf("resolveHeapDumpMethod() = %q, want inspector (default)", got)
	}
}

func TestResolveHeapDumpMethod_InvalidEnv(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_METHOD", "invalid")
	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})
	_, err := resolveHeapDumpMethod(cmd, &gatherOptions{heapDumpMethod: "inspector"})
	if err == nil {
		t.Error("resolveHeapDumpMethod() expected error for invalid env value, got nil")
	}
}

func TestResolveHeapDumpInstances_CLIFlag(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_INSTANCES", "env-instance")
	got := resolveHeapDumpInstances(&gatherOptions{heapDumpInstances: "cli-instance"})
	if got != "cli-instance" {
		t.Errorf("resolveHeapDumpInstances() = %q, want cli-instance", got)
	}
}

func TestResolveHeapDumpInstances_EnvFallback(t *testing.T) {
	t.Setenv("RHDH_HEAP_DUMP_INSTANCES", "env-instance")
	got := resolveHeapDumpInstances(&gatherOptions{})
	if got != "env-instance" {
		t.Errorf("resolveHeapDumpInstances() = %q, want env-instance", got)
	}
}

func noopClean(_, _, _, _ string) error { return nil }

func fakeClientFactory() (*kube.Client, error) {
	fakeClient := fakeclientset.NewSimpleClientset()
	fd := fakeClient.Discovery().(*fakediscovery.FakeDiscovery)
	scheme := runtime.NewScheme()
	dynClient := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}:                           "IngressList",
		{Group: "config.openshift.io", Version: "v1", Resource: "dnses"}:                             "DNSList",
		{Group: "operator.openshift.io", Version: "v1", Resource: "ingresscontrollers"}:              "IngressControllerList",
		{Group: "route.openshift.io", Version: "v1", Resource: "routes"}:                             "RouteList",
		{Group: "apps", Version: "v1", Resource: "deployments"}:                                      "DeploymentList",
		{Group: "apps", Version: "v1", Resource: "statefulsets"}:                                     "StatefulSetList",
		{Group: "apps", Version: "v1", Resource: "replicasets"}:                                      "ReplicaSetList",
		{Group: "rhdh.redhat.com", Version: "v1alpha3", Resource: "backstages"}:                      "BackstageList",
		{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}:                     "NetworkPolicyList",
		{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "adminnetworkpolicies"}:   "AdminNetworkPolicyList",
		{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "clusternetworkpolicies"}: "ClusterNetworkPolicyList",
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}:        "CustomResourceDefinitionList",
	})

	return &kube.Client{
		Clientset: fakeClient,
		Discovery: fd,
		Dynamic:   dynClient,
		Config:    &rest.Config{Host: "https://fake-server:6443"},
	}, nil
}

func TestRunGather_FullFlow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	// Exclude all collectors to avoid actual collection
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather: %v", err)
	}

	versionFile := filepath.Join(dir, "version")
	data, err := os.ReadFile(versionFile)
	if err != nil {
		t.Fatalf("version file not created: %v", err)
	}
	if !strings.Contains(string(data), "rhdh-must-gather") {
		t.Error("version file missing expected content")
	}

	if _, err := os.Stat(filepath.Join(dir, "sanitization-report.txt")); err != nil {
		t.Error("expected sanitization to run (sanitization-report.txt)")
	}
}

func TestRunGather_ClientFactoryError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		cleanFunc:      noopClean,
		clientFactory: func() (*kube.Client, error) {
			return nil, fmt.Errorf("no cluster available")
		},
	}
	err := runGather(cmd, opts)
	if err == nil {
		t.Fatal("expected error when client factory fails")
	}
	if !strings.Contains(err.Error(), "no cluster available") {
		t.Errorf("error = %q, want to contain 'no cluster available'", err)
	}
}

func TestRunGather_WithSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		withSecrets:    true,
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather: %v", err)
	}
}

func TestRunGather_WithHeapDumps(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod:    "sigusr2",
		withHeapDumps:     true,
		heapDumpInstances: "my-instance",
		clientFactory:     fakeClientFactory,
		cleanFunc:         noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather: %v", err)
	}
}

func TestRunGather_WithNamespaces(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		namespaces:     "ns1,ns2",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather: %v", err)
	}
}

// failingCollector is a test double that always returns an error.
type failingCollector struct {
	name string
}

func (f *failingCollector) Name() string { return f.name }

func (f *failingCollector) Run(_ context.Context, _ *collector.Config) error {
	return fmt.Errorf("simulated failure in %s", f.name)
}

// recordingCollector is a test double that records whether Run was called
// and writes a sentinel file into the output directory.
type recordingCollector struct {
	name string
	ran  bool
}

func (r *recordingCollector) Name() string { return r.name }

func (r *recordingCollector) Run(_ context.Context, cfg *collector.Config) error {
	r.ran = true
	dir := filepath.Join(cfg.BasePath, r.name)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "ran.txt"), []byte("ok\n"), 0o644)
	return nil
}

func TestRunGather_CollectorFailure_WritesMarkerAndExitsZero(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Register a failing collector temporarily
	origRegistry := make(map[string]collector.Collector, len(collector.Registry))
	for k, v := range collector.Registry {
		origRegistry[k] = v
	}
	collector.Registry["failing-test"] = &failingCollector{name: "failing-test"}
	defer func() {
		collector.Registry = origRegistry
	}()

	origScripts := mandatoryScripts
	mandatoryScripts = []string{"failing-test"}
	defer func() { mandatoryScripts = origScripts }()

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)

	// Must return nil (exit 0) to preserve Helm chart init-container
	// compatibility. The marker file is the signal, not the exit code.
	if err != nil {
		t.Fatalf("runGather should return nil on partial collection: %v", err)
	}

	// GATHER-INCOMPLETE.txt marker must exist
	markerPath := filepath.Join(dir, gatherIncompleteFile)
	data, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("%s marker not created: %v", gatherIncompleteFile, err)
	}
	content := string(data)
	if !strings.Contains(content, "failing-test") {
		t.Errorf("marker content missing collector name, got %q", content)
	}
	// Raw error text must NOT appear in the marker
	if strings.Contains(content, "simulated failure") {
		t.Error("marker must not contain raw error text (leak risk)")
	}

	// Sanitization must still have run
	if _, err := os.Stat(filepath.Join(dir, "sanitization-report.txt")); err != nil {
		t.Error("expected sanitization to run even when collectors fail")
	}
}

func TestRunGather_AllCollectorsSucceed_NoMarker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Register a recording collector and run it as the only mandatory script
	// so we prove a successful collector actually ran, not just that an empty
	// script list produces no marker.
	rec := &recordingCollector{name: "success-test"}
	origRegistry := make(map[string]collector.Collector, len(collector.Registry))
	for k, v := range collector.Registry {
		origRegistry[k] = v
	}
	collector.Registry["success-test"] = rec
	defer func() { collector.Registry = origRegistry }()

	origScripts := mandatoryScripts
	mandatoryScripts = []string{"success-test"}
	defer func() { mandatoryScripts = origScripts }()

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather should succeed: %v", err)
	}
	if !rec.ran {
		t.Fatal("successful collector was never executed")
	}

	// Verify collector output exists
	if _, err := os.Stat(filepath.Join(dir, "success-test", "ran.txt")); err != nil {
		t.Error("successful collector output missing")
	}

	markerPath := filepath.Join(dir, gatherIncompleteFile)
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Errorf("%s marker should not exist when all collectors succeed", gatherIncompleteFile)
	}
}

func TestRunGather_StaleMarkerRemoved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Plant a stale marker from a "previous run"
	staleMarker := filepath.Join(dir, gatherIncompleteFile)
	_ = os.WriteFile(staleMarker, []byte("stale"), 0o644)

	cmd := newRootCmd()
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather: %v", err)
	}
	// The stale marker must be gone after a successful run
	if _, err := os.Stat(staleMarker); !os.IsNotExist(err) {
		t.Error("stale marker should be removed on successful re-run")
	}
}

func TestRunGather_StaleMarkerRemovalFailureIsBestEffort(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Plant an unremovable stale marker: a non-empty directory at the
	// marker path makes os.Remove fail with ENOTEMPTY, exercising the
	// removal-failure warning path.
	staleMarker := filepath.Join(dir, gatherIncompleteFile)
	if err := os.MkdirAll(staleMarker, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleMarker, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := newRootCmd()
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	// Marker removal is best effort: a failed removal must not fail the
	// run or change the exit code.
	if err != nil {
		t.Fatalf("runGather should not fail when stale marker removal fails: %v", err)
	}

	// The unremovable marker path is still in place.
	if info, serr := os.Stat(staleMarker); serr != nil || !info.IsDir() {
		t.Errorf("expected the unremovable marker path to remain, got err=%v", serr)
	}
}

func TestRunGather_SetupFailure_PreservesExistingMarker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Marker from a previous partial run in this output directory
	markerPath := filepath.Join(dir, gatherIncompleteFile)
	if werr := os.WriteFile(markerPath, []byte("previous run was incomplete\n"), 0o644); werr != nil {
		t.Fatal(werr)
	}

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		// Fail during setup, before any collector runs.
		clientFactory: func() (*kube.Client, error) {
			return nil, fmt.Errorf("simulated setup failure")
		},
		cleanFunc: noopClean,
	}
	err := runGather(cmd, opts)
	if err == nil {
		t.Fatal("expected runGather to fail when the Kubernetes client cannot be created")
	}

	// The previous marker must survive a failed rerun: the rerun never
	// reached collection, so the bundle is no more complete than before
	// and must keep its warning.
	data, rerr := os.ReadFile(markerPath)
	if rerr != nil {
		t.Fatalf("previous %s marker was removed by a failed rerun: %v", gatherIncompleteFile, rerr)
	}
	if !strings.Contains(string(data), "previous run was incomplete") {
		t.Errorf("marker content was overwritten, got %q", string(data))
	}
}

// routeListFailureClientFactory simulates a cluster where the Route API
// exists but listing routes is denied — a representative production
// failure that Route.Run records via writeCollectError while still
// returning nil.
func routeListFailureClientFactory() (*kube.Client, error) {
	client, err := fakeClientFactory()
	if err != nil {
		return nil, err
	}
	fd := client.Discovery.(*fakediscovery.FakeDiscovery)
	fd.Resources = append(fd.Resources, &metav1.APIResourceList{GroupVersion: "route.openshift.io/v1"})
	client.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "routes",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("route list denied")
		})
	return client, nil
}

func TestRunGather_RecordedCollectorFailure_WritesMarker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	// Run the real route collector; its list call fails against the fake
	// client. Production collectors record such failures on the config
	// instead of returning them, so the gather loop must drain the
	// record to mark the run incomplete.
	origScripts := mandatoryScripts
	mandatoryScripts = []string{"route"}
	defer func() { mandatoryScripts = origScripts }()

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  routeListFailureClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd, opts)
	if err != nil {
		t.Fatalf("runGather should return nil on partial collection: %v", err)
	}

	// The marker must name the collector that recorded the failure.
	data, rerr := os.ReadFile(filepath.Join(dir, gatherIncompleteFile))
	if rerr != nil {
		t.Fatalf("%s marker not created for a recorded production failure: %v", gatherIncompleteFile, rerr)
	}
	if !strings.Contains(string(data), "route") {
		t.Errorf("marker missing route collector, got %q", string(data))
	}

	// Partial artifacts must still be present: writeCollectError wrote
	// the failure into the bundle.
	routesData, rerr := os.ReadFile(filepath.Join(dir, "all-routes.txt"))
	if rerr != nil {
		t.Fatalf("all-routes.txt missing: %v", rerr)
	}
	if !strings.Contains(string(routesData), "route list denied") {
		t.Errorf("expected recorded error in all-routes.txt, got %q", string(routesData))
	}
}

func TestRunGather_HealthyCollectorRunsAfterFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	origRegistry := make(map[string]collector.Collector, len(collector.Registry))
	for k, v := range collector.Registry {
		origRegistry[k] = v
	}
	collector.Registry["failing-test"] = &failingCollector{name: "failing-test"}
	rec := &recordingCollector{name: "after-failure"}
	collector.Registry["after-failure"] = rec
	defer func() { collector.Registry = origRegistry }()

	origScripts := mandatoryScripts
	mandatoryScripts = []string{"failing-test", "after-failure"}
	defer func() { mandatoryScripts = origScripts }()

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	_ = runGather(cmd, opts)

	// The healthy collector MUST have been executed despite the earlier failure
	if !rec.ran {
		t.Fatal("healthy collector after failure was not executed — collection aborted early")
	}
	if _, err := os.Stat(filepath.Join(dir, "after-failure", "ran.txt")); err != nil {
		t.Error("healthy collector output file missing — it did not write its data")
	}

	// Marker exists because one collector failed
	data, err := os.ReadFile(filepath.Join(dir, gatherIncompleteFile))
	if err != nil {
		t.Fatalf("marker not created: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "Failed collectors (1)") {
		t.Errorf("expected exactly 1 failure, got %q", content)
	}
	if !strings.Contains(content, "failing-test") {
		t.Errorf("expected failing-test in marker, got %q", content)
	}
	// The healthy collector must NOT appear in the failure list
	if strings.Contains(content, "after-failure") {
		t.Error("healthy collector should not be listed as failed")
	}
}

func TestWriteGatherIncomplete(t *testing.T) {
	t.Run("failures only", func(t *testing.T) {
		dir := t.TempDir()
		failures := []collectorFailure{
			{name: "platform"},
			{name: "helm"},
		}
		writeGatherIncomplete(dir, failures, false)

		data, err := os.ReadFile(filepath.Join(dir, gatherIncompleteFile))
		if err != nil {
			t.Fatalf("marker not written: %v", err)
		}
		content := string(data)
		if !strings.Contains(content, "Failed collectors (2)") {
			t.Errorf("missing failure count, got %q", content)
		}
		if !strings.Contains(content, "- platform") {
			t.Errorf("missing platform entry, got %q", content)
		}
		if !strings.Contains(content, "- helm") {
			t.Errorf("missing helm entry, got %q", content)
		}
		if strings.Contains(content, "interrupted") {
			t.Error("should not mention interrupt when not interrupted")
		}
	})

	t.Run("interrupted", func(t *testing.T) {
		dir := t.TempDir()
		writeGatherIncomplete(dir, nil, true)

		data, err := os.ReadFile(filepath.Join(dir, gatherIncompleteFile))
		if err != nil {
			t.Fatalf("marker not written: %v", err)
		}
		content := string(data)
		if !strings.Contains(content, "interrupted by signal") {
			t.Errorf("missing interrupt reason, got %q", content)
		}
	})

	t.Run("failures and interrupted", func(t *testing.T) {
		dir := t.TempDir()
		failures := []collectorFailure{
			{name: "operator"},
		}
		writeGatherIncomplete(dir, failures, true)

		data, err := os.ReadFile(filepath.Join(dir, gatherIncompleteFile))
		if err != nil {
			t.Fatalf("marker not written: %v", err)
		}
		content := string(data)
		if !strings.Contains(content, "interrupted by signal") {
			t.Errorf("missing interrupt, got %q", content)
		}
		if !strings.Contains(content, "- operator") {
			t.Errorf("missing failure, got %q", content)
		}
	})

	t.Run("marker write failure does not panic", func(t *testing.T) {
		// Write to a non-existent directory — the write fails. The
		// function logs a warning but must not panic. We verify no
		// file was created (the directory doesn't exist) and that the
		// function returns without error.
		dir := filepath.Join(t.TempDir(), "nonexistent-subdir")
		writeGatherIncomplete(dir, nil, true)
		if _, err := os.Stat(filepath.Join(dir, gatherIncompleteFile)); !os.IsNotExist(err) {
			t.Error("marker file should not exist when directory is missing")
		}
	})
}

func TestWriteGatherIncomplete_SanitizerProcessesMarker(t *testing.T) {
	// Prove the .txt extension routes the marker through sanitizeText by
	// planting a synthetic password parameter. The pattern is obviously
	// non-secret (a fixed test fixture), but the sanitizer's passwdRe
	// regex treats it as sensitive and redacts it.
	dir := t.TempDir()
	markerPath := filepath.Join(dir, gatherIncompleteFile)
	fixture := "password=FAKE-TEST-FIXTURE-NOT-A-REAL-SECRET"
	content := "RHDH must-gather collection was incomplete.\n\n" + fixture + "\n"
	_ = os.WriteFile(markerPath, []byte(content), 0o644)

	// Run the real sanitizer
	sanitize.Run(dir, nil)

	data, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("marker file missing after sanitization: %v", err)
	}
	if strings.Contains(string(data), "FAKE-TEST-FIXTURE") {
		t.Error("sanitizer did not process marker file — the .txt extension is not routing through sanitizeText")
	}
	if !strings.Contains(string(data), "REDACTED") {
		t.Error("expected [REDACTED] in sanitized marker")
	}
}

// TestRunGather_Regression_MarkerOnFailure is the regression test for
// RHDHBUGS-4120. On unmodified main (b073279) this test fails because
// runGather returns nil and writes no marker when a collector fails.
// On the fix branch it passes.
func TestRunGather_Regression_MarkerOnFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	origRegistry := make(map[string]collector.Collector, len(collector.Registry))
	for k, v := range collector.Registry {
		origRegistry[k] = v
	}
	collector.Registry["regression-fail"] = &failingCollector{name: "regression-fail"}
	defer func() { collector.Registry = origRegistry }()

	origScripts := mandatoryScripts
	mandatoryScripts = []string{"regression-fail"}
	defer func() { mandatoryScripts = origScripts }()

	cmd := newRootCmd()
	_ = cmd.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	_ = runGather(cmd, opts)

	// This is the assertion that fails on main: the marker file must exist.
	markerPath := filepath.Join(dir, "GATHER-INCOMPLETE.txt")
	if _, err := os.Stat(markerPath); os.IsNotExist(err) {
		t.Fatal("REGRESSION RHDHBUGS-4120: collector failed but no GATHER-INCOMPLETE.txt marker was written")
	}
}

func TestRunGather_UnknownCollector(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE_COLLECTION_PATH", dir)

	cmd := newRootCmd()
	// Exclude all mandatory scripts
	args := make([]string, 0, len(mandatoryScripts))
	for _, s := range mandatoryScripts {
		args = append(args, "--without-"+s)
	}
	_ = cmd.ParseFlags(args)

	// Add a nonexistent collector to the mandatory list temporarily
	origScripts := mandatoryScripts
	mandatoryScripts = []string{"nonexistent-collector"}
	defer func() { mandatoryScripts = origScripts }()

	// Re-parse without exclusions so the unknown collector is included
	cmd2 := newRootCmd()
	_ = cmd2.ParseFlags([]string{})

	opts := &gatherOptions{
		heapDumpMethod: "inspector",
		clientFactory:  fakeClientFactory,
		cleanFunc:      noopClean,
	}
	err := runGather(cmd2, opts)
	if err != nil {
		t.Fatalf("runGather should not fail for unknown collector: %v", err)
	}
}

func TestCollectPodLogs_NotInPod(t *testing.T) {
	client, _ := fakeClientFactory()
	dir := t.TempDir()

	orig := serviceAccountNSFile
	serviceAccountNSFile = filepath.Join(t.TempDir(), "nonexistent")
	defer func() { serviceAccountNSFile = orig }()

	t.Setenv("POD_NAME", "")

	collectPodLogs(t.Context(), client, dir)

	if _, err := os.Stat(filepath.Join(dir, "must-gather.log")); !os.IsNotExist(err) {
		t.Error("expected no log file when not running in a pod")
	}
}

func TestCollectPodLogs_NoPodName(t *testing.T) {
	client, _ := fakeClientFactory()
	dir := t.TempDir()

	nsFile := filepath.Join(dir, "namespace")
	_ = os.WriteFile(nsFile, []byte("test-ns"), 0o644)
	orig := serviceAccountNSFile
	serviceAccountNSFile = nsFile
	defer func() { serviceAccountNSFile = orig }()

	t.Setenv("POD_NAME", "")

	outDir := t.TempDir()
	collectPodLogs(t.Context(), client, outDir)

	if _, err := os.Stat(filepath.Join(outDir, "must-gather.log")); !os.IsNotExist(err) {
		t.Error("expected no log file when POD_NAME is empty")
	}
}

func TestCollectPodLogs_Success(t *testing.T) {
	logContent := "2024-01-01T00:00:00Z test log line\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(logContent))
	}))
	defer srv.Close()

	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	client := &kube.Client{
		Clientset: clientset,
		Config:    &rest.Config{Host: srv.URL},
	}

	dir := t.TempDir()
	nsFile := filepath.Join(dir, "namespace")
	_ = os.WriteFile(nsFile, []byte("test-ns"), 0o644)
	orig := serviceAccountNSFile
	serviceAccountNSFile = nsFile
	defer func() { serviceAccountNSFile = orig }()

	t.Setenv("POD_NAME", "my-gather-pod")

	outDir := t.TempDir()
	collectPodLogs(t.Context(), client, outDir)

	data, err := os.ReadFile(filepath.Join(outDir, "must-gather.log"))
	if err != nil {
		t.Fatal("expected must-gather.log to be created")
	}
	if string(data) != logContent {
		t.Errorf("log content = %q, want %q", data, logContent)
	}
}

package collector

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newPprofTestConfig(t *testing.T, basePath string, opts ...testConfigOption) *Config {
	t.Helper()
	cfg := newTestConfig(t, basePath, opts...)
	cfg.WithHeapDumps = true
	return cfg
}

func pprofEnv(addr string) []corev1.EnvVar {
	if addr == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: operatorPprofEnv, Value: addr}}
}

func operatorDeployment(ns, addr string) *appsv1.Deployment {
	labels := map[string]string{"app": "rhdh-operator"}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "rhdh-operator", Namespace: ns, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "manager", Env: pprofEnv(addr)}},
				},
			},
		},
	}
}

func operatorPod(ns, name, addr string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    map[string]string{"app": "rhdh-operator"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "manager", Env: pprofEnv(addr)}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func gzipProfile() []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("pprof-test-payload"))
	_ = zw.Close()
	return buf.Bytes()
}

func stubOperatorPortForward(t *testing.T, port int) {
	t.Helper()
	old := pprofStartPortForward
	pprofStartPortForward = func(_ *Config, _, _ string, _ int, _ chan struct{}, _ string) (int, error) {
		return port, nil
	}
	t.Cleanup(func() { pprofStartPortForward = old })
}

func newPprofTestServer(t *testing.T, failAllocs bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pprof index"))
	})
	mux.HandleFunc("/debug/pprof/heap", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("gc") != "1" {
			http.Error(w, "missing gc=1", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(gzipProfile())
	})
	mux.HandleFunc("/debug/pprof/allocs", func(w http.ResponseWriter, _ *http.Request) {
		if failAllocs {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(gzipProfile())
	})
	mux.HandleFunc("/debug/pprof/goroutine", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("goroutine 1 [running]:\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestPprofPortFromAddress(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		want    int
		wantErr bool
	}{
		{"loopback", "127.0.0.1:6060", 6060, false},
		{"hostless", ":6060", 6060, false},
		{"all interfaces", "0.0.0.0:6060", 6060, false},
		{"empty", "", 0, true},
		{"valueFrom", "<valueFrom>", 0, true},
		{"missing port", "127.0.0.1", 0, true},
		{"non-numeric port", "127.0.0.1:notaport", 0, true},
		{"port out of range", "127.0.0.1:70000", 0, true},
		{"label selector", "app=rhdh-operator", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pprofPortFromAddress(tt.addr)
			if (err != nil) != tt.wantErr {
				t.Fatalf("pprofPortFromAddress(%q) error = %v, wantErr %v", tt.addr, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("pprofPortFromAddress(%q) = %d, want %d", tt.addr, got, tt.want)
			}
		})
	}
}

func TestNormalizePprofAddress(t *testing.T) {
	tests := []struct{ in, want string }{
		{"0", ""},
		{"  ", ""},
		{" 127.0.0.1:6060 ", "127.0.0.1:6060"},
		{"0.0.0.0:6060", "0.0.0.0:6060"},
	}
	for _, tt := range tests {
		if got := normalizePprofAddress(tt.in); got != tt.want {
			t.Errorf("normalizePprofAddress(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestPprofAddressFromContainers(t *testing.T) {
	env := func(v string) []corev1.EnvVar {
		return []corev1.EnvVar{{Name: operatorPprofEnv, Value: v}}
	}
	tests := []struct {
		name       string
		containers []corev1.Container
		want       string
	}{
		{
			name: "prefers manager",
			containers: []corev1.Container{
				{Name: "sidecar", Env: env("1.1.1.1:1")},
				{Name: "manager", Env: env("2.2.2.2:2")},
			},
			want: "2.2.2.2:2",
		},
		{
			name: "falls back to any container",
			containers: []corev1.Container{
				{Name: "sidecar", Env: env("1.1.1.1:1")},
			},
			want: "1.1.1.1:1",
		},
		{
			name:       "empty",
			containers: []corev1.Container{{Name: "manager"}},
			want:       "",
		},
		{
			name: "valueFrom is not resolvable",
			containers: []corev1.Container{{
				Name: "manager",
				Env: []corev1.EnvVar{{
					Name: operatorPprofEnv,
					ValueFrom: &corev1.EnvVarSource{
						FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
					},
				}},
			}},
			want: "<valueFrom>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pprofAddressFromContainers(tt.containers); got != tt.want {
				t.Errorf("pprofAddressFromContainers() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidatePprofPayload(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := validatePprofPayload(write("heap.gz", gzipProfile()), true); err != nil {
		t.Errorf("gzip payload rejected: %v", err)
	}
	if err := validatePprofPayload(write("heap.txt", []byte("not gzip")), true); err == nil {
		t.Error("non-gzip binary payload accepted")
	}
	if err := validatePprofPayload(write("empty.gz", nil), true); err == nil {
		t.Error("empty payload accepted")
	}
	if err := validatePprofPayload(write("goroutine.txt", []byte("not gzip")), false); err != nil {
		t.Errorf("text payload rejected: %v", err)
	}

	// A truncated header is rejected by gzip.NewReader before the payload is
	// read.
	truncHeader := gzipProfile()
	if len(truncHeader) > 4 {
		truncHeader = truncHeader[:4]
	}
	if err := validatePprofPayload(write("trunc-header.gz", truncHeader), true); err == nil {
		t.Error("truncated gzip header accepted")
	}

	// Removing the final trailer byte leaves a valid gzip header and body, so
	// gzip.NewReader accepts it. This exercises the full-stream read that
	// catches a missing trailer instead of failing during header parsing.
	missingTrailer := gzipProfile()
	missingTrailer = missingTrailer[:len(missingTrailer)-1]
	zr, err := gzip.NewReader(bytes.NewReader(missingTrailer))
	if err != nil {
		t.Fatalf("missing-trailer fixture does not parse as gzip: %v", err)
	}
	_ = zr.Close()
	if err := validatePprofPayload(write("trunc-trailer.gz", missingTrailer), true); err == nil {
		t.Error("gzip with a missing trailer accepted")
	}
}

func TestFetchPprofArtifact(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		binary  bool
		wantErr bool
	}{
		{
			name: "success",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(gzipProfile())
			},
			binary: true,
		},
		{
			name: "server error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			binary:  true,
			wantErr: true,
		},
		{
			name:    "empty body",
			handler: func(http.ResponseWriter, *http.Request) {},
			binary:  true,
			wantErr: true,
		},
		{
			name: "non-gzip body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("plain text"))
			},
			binary:  true,
			wantErr: true,
		},
		{
			name: "text body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("goroutine 1 [running]:"))
			},
			binary: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			dest := filepath.Join(t.TempDir(), "profile")
			err := fetchPprofArtifact(context.Background(), srv.Client(), srv.URL, dest, tt.binary)
			if (err != nil) != tt.wantErr {
				t.Fatalf("fetchPprofArtifact() error = %v, wantErr %v", err, tt.wantErr)
			}
			if _, statErr := os.Stat(dest + ".tmp"); statErr == nil {
				t.Error("temporary file was left behind")
			}
			if !tt.wantErr {
				if _, statErr := os.Stat(dest); statErr != nil {
					t.Errorf("expected destination file: %v", statErr)
				}
			}
		})
	}
}

func TestProbePprof(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("pprof"))
		}))
		defer srv.Close()
		if err := probePprof(context.Background(), srv.Client(), srv.URL); err != nil {
			t.Errorf("probePprof() error = %v", err)
		}
	})
	t.Run("server error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		if err := probePprof(context.Background(), srv.Client(), srv.URL); err == nil {
			t.Error("probePprof() accepted a 500 response")
		}
	})
}

func TestPprofClientRejectsRedirects(t *testing.T) {
	hit := false
	dest := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hit = true
	}))
	t.Cleanup(dest.Close)

	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/debug/pprof/", http.StatusFound)
	}))
	t.Cleanup(src.Close)

	client := newPprofHTTPClient(5 * time.Second)

	t.Run("probePprof", func(t *testing.T) {
		hit = false
		err := probePprof(context.Background(), client, src.URL)
		if err == nil {
			t.Fatal("expected redirect to fail probe")
		}
		if !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("expected redirect error, got: %v", err)
		}
		if hit {
			t.Fatal("redirect destination was contacted")
		}
	})
	t.Run("fetchPprofArtifact", func(t *testing.T) {
		hit = false
		destFile := filepath.Join(t.TempDir(), "operator-heap.pb.gz")
		err := fetchPprofArtifact(context.Background(), client, src.URL+"/debug/pprof/heap", destFile, true)
		if err == nil {
			t.Fatal("expected redirect to fail fetch")
		}
		if !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("expected redirect error, got: %v", err)
		}
		if hit {
			t.Fatal("redirect destination was contacted")
		}
	})
}

func TestGatherOperatorPprof_NoDeployment(t *testing.T) {
	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir)

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	if _, err := os.Stat(filepath.Join(dir, "operator")); !os.IsNotExist(err) {
		t.Errorf("operator dir should not be created without a deployment, stat err = %v", err)
	}
}

func TestGatherOperatorPprof_NotEnabled(t *testing.T) {
	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir, withTypedObjs(
		operatorDeployment("rhdh-operator", ""),
		operatorPod("rhdh-operator", "rhdh-operator-abc", ""),
	))

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	podDir := filepath.Join(dir, "operator", "ns=rhdh-operator", "pprof", "pod=rhdh-operator-abc")
	if _, err := os.Stat(filepath.Join(podDir, "pprof-not-enabled.txt")); err != nil {
		t.Errorf("expected pprof-not-enabled.txt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(podDir, "operator-heap.pb.gz")); err == nil {
		t.Error("unexpected heap profile when pprof is disabled")
	}
}

func TestGatherOperatorPprof_NamespaceFilterStillCollects(t *testing.T) {
	srv := newPprofTestServer(t, false)
	stubOperatorPortForward(t, serverPort(t, srv))

	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir, withTypedObjs(
		operatorDeployment("rhdh-operator", "127.0.0.1:6060"),
		operatorPod("rhdh-operator", "rhdh-operator-abc", "127.0.0.1:6060"),
	))
	cfg.TargetNamespaces = []string{"app-ns"}

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	podDir := filepath.Join(dir, "operator", "ns=rhdh-operator", "pprof", "pod=rhdh-operator-abc")
	if _, err := os.Stat(filepath.Join(podDir, "operator-heap.pb.gz")); err != nil {
		t.Errorf("expected pprof collection despite --namespaces filter: %v", err)
	}
}

func TestGatherOperatorPprof_SkipsTerminatingPod(t *testing.T) {
	dir := t.TempDir()
	pod := operatorPod("rhdh-operator", "rhdh-operator-abc", "127.0.0.1:6060")
	now := metav1.Now()
	pod.DeletionTimestamp = &now

	cfg := newPprofTestConfig(t, dir, withTypedObjs(
		operatorDeployment("rhdh-operator", "127.0.0.1:6060"),
		pod,
	))

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	pprofDir := filepath.Join(dir, "operator", "ns=rhdh-operator", "pprof")
	if _, err := os.Stat(filepath.Join(pprofDir, "no-pods.txt")); err != nil {
		t.Errorf("expected no-pods.txt: %v", err)
	}
}

func TestGatherOperatorPprof_Success(t *testing.T) {
	srv := newPprofTestServer(t, false)
	stubOperatorPortForward(t, serverPort(t, srv))

	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir, withTypedObjs(
		operatorDeployment("rhdh-operator", "127.0.0.1:6060"),
		operatorPod("rhdh-operator", "rhdh-operator-abc", "127.0.0.1:6060"),
	))

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	podDir := filepath.Join(dir, "operator", "ns=rhdh-operator", "pprof", "pod=rhdh-operator-abc")
	for _, name := range []string{
		"operator-heap.pb.gz", "operator-allocs.pb.gz", "operator-goroutine.txt",
		"pprof-analysis.txt", "pprof.log", "pod-spec.yaml",
	} {
		if _, err := os.Stat(filepath.Join(podDir, name)); err != nil {
			t.Errorf("expected %s: %v", name, err)
		}
	}
	heap, err := os.ReadFile(filepath.Join(podDir, "operator-heap.pb.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(heap) < 2 || heap[0] != 0x1f || heap[1] != 0x8b {
		t.Errorf("heap profile does not start with the gzip magic: % x", heap)
	}
}

func TestGatherOperatorPprof_PartialFailure(t *testing.T) {
	srv := newPprofTestServer(t, true)
	stubOperatorPortForward(t, serverPort(t, srv))

	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir, withTypedObjs(
		operatorDeployment("rhdh-operator", "127.0.0.1:6060"),
		operatorPod("rhdh-operator", "rhdh-operator-abc", "127.0.0.1:6060"),
	))

	(&Operator{}).gatherOperatorPprof(context.Background(), cfg, filepath.Join(dir, "operator"))

	podDir := filepath.Join(dir, "operator", "ns=rhdh-operator", "pprof", "pod=rhdh-operator-abc")
	if _, err := os.Stat(filepath.Join(podDir, "collection-failed.txt")); err != nil {
		t.Errorf("expected collection-failed.txt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(podDir, "pprof-analysis.txt")); err == nil {
		t.Error("pprof-analysis.txt must not be written on a partial capture")
	}
	for _, name := range []string{"operator-heap.pb.gz", "operator-goroutine.txt"} {
		if _, err := os.Stat(filepath.Join(podDir, name)); err != nil {
			t.Errorf("successful artifact %s should remain: %v", name, err)
		}
	}
}

func TestOperatorPprofFailureText(t *testing.T) {
	tests := []struct {
		name    string
		depAddr string
		podAddr string
		want    string
	}{
		{"deployment set pod unset", "127.0.0.1:6060", "", "Restart"},
		{"both set", "127.0.0.1:6060", "127.0.0.1:6060", "predates pprof support"},
		{"pod set deployment unset", "", "127.0.0.1:6060", "no longer does"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := operatorPprofFailureText("rhdh-operator", "pod-a", 6060, tt.depAddr, tt.podAddr, "reason")
			if !strings.Contains(got, tt.want) {
				t.Errorf("operatorPprofFailureText() missing %q:\n%s", tt.want, got)
			}
		})
	}
}

func TestCollectOperatorPprofForDeployment_ListError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := newPprofTestConfig(t, dir)
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("list", "pods",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("forbidden")
		})

	o := &Operator{}
	pprofDir := filepath.Join(dir, "pprof")
	_ = os.MkdirAll(pprofDir, 0o755)
	o.collectOperatorPprofForDeployment(context.Background(), cfg,
		operatorDeployment("rhdh-operator", ":8080"), pprofDir)

	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list operator pods") {
		t.Errorf("recorded failure = %q, want it to mention 'list operator pods'", recorded[0].Error())
	}
}

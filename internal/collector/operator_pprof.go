package collector

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

const (
	operatorLabelSelector       = "app=rhdh-operator"
	operatorPprofEnv            = "PPROF_BIND_ADDRESS"
	operatorPprofDefaultAddress = "127.0.0.1:6060"
	operatorPprofDefaultTimeout = 60 // seconds
	operatorPprofReadyWait      = 15 * time.Second
	operatorPprofProbeTimeout   = 10 * time.Second
)

// Test seam: unit tests substitute a local httptest for the SPDY forwarder.
var pprofStartPortForward = startOperatorPprofPortForward

type pprofArtifact struct {
	file   string
	path   string
	binary bool
}

var operatorPprofArtifacts = []pprofArtifact{
	{file: "operator-heap.pb.gz", path: "/debug/pprof/heap?gc=1", binary: true},
	{file: "operator-allocs.pb.gz", path: "/debug/pprof/allocs", binary: true},
	{file: "operator-goroutine.txt", path: "/debug/pprof/goroutine?debug=2"},
}

func operatorPprofTimeout() time.Duration {
	if s := os.Getenv("OPERATOR_PPROF_TIMEOUT"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			return time.Duration(v) * time.Second
		}
	}
	return operatorPprofDefaultTimeout * time.Second
}

// startOperatorPprofPortForward starts a port-forward to the operator's pprof
// port and waits until it is ready. It returns the OS-assigned local port so
// sequential replicas never contend for the same local port and any valid
// remote port works.
func startOperatorPprofPortForward(cfg *Config, ns, pod string, remotePort int, stopCh chan struct{}, logFile string) (int, error) {
	readyCh := make(chan struct{})
	fw, err := startPortForward(cfg, ns, pod, remotePort, stopCh, readyCh, logFile)
	if err != nil {
		return 0, err
	}

	select {
	case <-readyCh:
	case <-time.After(operatorPprofReadyWait):
		return 0, fmt.Errorf("port-forward did not become ready within %s", operatorPprofReadyWait)
	}

	return forwardedLocalPort(fw)
}

func newPprofHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("pprof redirects are not followed")
		},
	}
}

// normalizePprofAddress treats controller-runtime's "0" as disabled.
func normalizePprofAddress(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "0" {
		return ""
	}
	return addr
}

func pprofPortFromAddress(addr string) (int, error) {
	if addr == "" {
		return 0, fmt.Errorf("%s is empty", operatorPprofEnv)
	}
	if addr == "<valueFrom>" {
		return 0, fmt.Errorf("%s is set from a valueFrom reference; must-gather cannot resolve it from the pod spec", operatorPprofEnv)
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, fmt.Errorf("%s %q must be host:port (for example 127.0.0.1:6060): %w", operatorPprofEnv, addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s %q has an invalid port", operatorPprofEnv, addr)
	}
	return port, nil
}

func pprofEnvValue(c corev1.Container) string {
	for _, e := range c.Env {
		if e.Name != operatorPprofEnv {
			continue
		}
		if e.Value != "" {
			return e.Value
		}
		if e.ValueFrom != nil {
			return "<valueFrom>"
		}
	}
	return ""
}

func pprofAddressFromContainers(containers []corev1.Container) string {
	for _, c := range containers {
		if c.Name != "manager" {
			continue
		}
		if v := pprofEnvValue(c); v != "" {
			return v
		}
	}
	for _, c := range containers {
		if v := pprofEnvValue(c); v != "" {
			return v
		}
	}
	return ""
}

func operatorPodSelector(dep *appsv1.Deployment) string {
	if dep.Spec.Selector != nil {
		if selector, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector); err == nil {
			return selector.String()
		}
	}
	return operatorLabelSelector
}

// gatherOperatorPprof is called from Operator.Run (not the namespace loop).
// It deliberately ignores --namespaces when cluster-wide listing works: the
// operator is cluster infrastructure and is the diagnostic target. That bypass
// needs cluster-scoped list permission (chart default rbac.scope=cluster).
// If the cluster-wide list fails, we fall back to cfg.Namespaces() only.
func (o *Operator) gatherOperatorPprof(ctx context.Context, cfg *Config, outDir string) {
	if !cfg.WithHeapDumps {
		return
	}

	deps := o.listOperatorDeployments(ctx, cfg)
	if len(deps) == 0 {
		log.Info("No RHDH Operator deployment found; skipping Go pprof collection")
		return
	}

	for i := range deps {
		if cfg.IsInterrupted() {
			return
		}
		dep := &deps[i]
		log.Info("Collecting Go pprof profiles from operator deployment %s/%s", dep.Namespace, dep.Name)
		o.collectOperatorPprofForDeployment(ctx, cfg, dep,
			filepath.Join(outDir, "ns="+dep.Namespace, "pprof"))
	}
}

func (o *Operator) listOperatorDeployments(ctx context.Context, cfg *Config) []appsv1.Deployment {
	list, err := cfg.Client.Clientset.AppsV1().Deployments("").List(ctx, metav1.ListOptions{
		LabelSelector: operatorLabelSelector,
	})
	if err == nil {
		return list.Items
	}

	log.Warn("Cluster-wide operator Deployment list failed (%v); falling back to target namespaces", err)
	var out []appsv1.Deployment
	for _, ns := range cfg.Namespaces() {
		nsList, nsErr := cfg.Client.Clientset.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{
			LabelSelector: operatorLabelSelector,
		})
		if nsErr != nil {
			log.Warn("Failed to list operator Deployments in %s: %v", ns, nsErr)
			continue
		}
		out = append(out, nsList.Items...)
	}
	return out
}

func (o *Operator) collectOperatorPprofForDeployment(ctx context.Context, cfg *Config, dep *appsv1.Deployment, pprofDir string) {
	_ = os.MkdirAll(pprofDir, 0o755)
	writeResource(filepath.Join(pprofDir, "deployment.yaml"), dep)

	depAddr := normalizePprofAddress(pprofAddressFromContainers(dep.Spec.Template.Spec.Containers))

	pods, err := cfg.Client.Clientset.CoreV1().Pods(dep.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: operatorPodSelector(dep),
	})
	if err != nil {
		cfg.writeCollectError(filepath.Join(pprofDir, "list-pods.txt"), "list operator pods", err)
		return
	}

	var running int
	for i := range pods.Items {
		if cfg.IsInterrupted() {
			return
		}
		pod := &pods.Items[i]
		if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
			continue
		}
		running++

		podAddr := normalizePprofAddress(pprofAddressFromContainers(pod.Spec.Containers))
		o.collectOperatorPprofFromPod(ctx, cfg, pod, depAddr, podAddr,
			filepath.Join(pprofDir, "pod="+pod.Name))
	}

	if running == 0 {
		log.Warn("No running operator pods found in %s; skipping Go pprof collection", dep.Namespace)
		_ = os.WriteFile(filepath.Join(pprofDir, "no-pods.txt"),
			[]byte(fmt.Sprintf("No running pods found for operator deployment %s/%s\n",
				dep.Namespace, dep.Name)), 0o644)
	}
}

func (o *Operator) collectOperatorPprofFromPod(ctx context.Context, cfg *Config, pod *corev1.Pod, depAddr, podAddr, podDir string) {
	ns := pod.Namespace
	_ = os.MkdirAll(podDir, 0o755)
	writeResource(filepath.Join(podDir, "pod-spec.yaml"), pod)

	logFile := filepath.Join(podDir, "pprof.log")

	if depAddr == "" && podAddr == "" {
		log.Warn("Go pprof is not enabled on operator pod %s/%s; skipping (set %s to enable)",
			ns, pod.Name, operatorPprofEnv)
		appendLog(logFile, "%s is not set on the operator Deployment or pod; pprof collection skipped.\n",
			operatorPprofEnv)
		_ = os.WriteFile(filepath.Join(podDir, "pprof-not-enabled.txt"),
			[]byte(operatorPprofNotEnabledText(ns)), 0o644)
		return
	}

	effectiveAddr := podAddr
	if effectiveAddr == "" {
		effectiveAddr = depAddr
	}
	remotePort, err := pprofPortFromAddress(effectiveAddr)
	if err != nil {
		appendLog(logFile, "Invalid %s: %v\n", operatorPprofEnv, err)
		log.Warn("Invalid %s on operator pod %s/%s: %v", operatorPprofEnv, ns, pod.Name, err)
		_ = os.WriteFile(filepath.Join(podDir, "collection-failed.txt"),
			[]byte(operatorPprofFailureText(ns, pod.Name, 0, depAddr, podAddr, err.Error())), 0o644)
		return
	}

	timeout := operatorPprofTimeout()
	stopCh := make(chan struct{})
	// Close stopCh on every exit path, including when startOperatorPprofPortForward
	// starts the forwarder but then fails waiting for ready / reading the local port.
	defer func() {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}()
	localPort, err := pprofStartPortForward(cfg, ns, pod.Name, remotePort, stopCh, logFile)
	if err != nil {
		appendLog(logFile, "Failed to start port-forward: %v\n", err)
		log.Warn("Failed to port-forward to operator pod %s/%s: %v", ns, pod.Name, err)
		_ = os.WriteFile(filepath.Join(podDir, "collection-failed.txt"),
			[]byte(operatorPprofFailureText(ns, pod.Name, remotePort, depAddr, podAddr, err.Error())), 0o644)
		return
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", localPort)
	client := newPprofHTTPClient(timeout)
	defer client.CloseIdleConnections()

	if err := probePprof(ctx, client, baseURL); err != nil {
		appendLog(logFile, "pprof probe failed: %v\n", err)
		log.Warn("Go pprof endpoint unreachable on operator pod %s/%s: %v", ns, pod.Name, err)
		_ = os.WriteFile(filepath.Join(podDir, "collection-failed.txt"),
			[]byte(operatorPprofFailureText(ns, pod.Name, remotePort, depAddr, podAddr, err.Error())), 0o644)
		return
	}
	appendLog(logFile, "Port-forward established: 127.0.0.1:%d -> %s:%d\n", localPort, pod.Name, remotePort)

	collected := 0
	for _, artifact := range operatorPprofArtifacts {
		dest := filepath.Join(podDir, artifact.file)
		if err := fetchPprofArtifact(ctx, client, baseURL+artifact.path, dest, artifact.binary); err != nil {
			appendLog(logFile, "%s failed: %v\n", artifact.file, err)
			log.Warn("Failed to collect %s from operator pod %s/%s: %v",
				artifact.file, ns, pod.Name, err)
			continue
		}
		if fi, statErr := os.Stat(dest); statErr == nil {
			appendLog(logFile, "Collected %s (%s)\n", artifact.file, humanSize(fi.Size()))
		}
		collected++
	}

	switch {
	case collected == 0:
		_ = os.WriteFile(filepath.Join(podDir, "collection-failed.txt"),
			[]byte(operatorPprofFailureText(ns, pod.Name, remotePort, depAddr, podAddr,
				"the endpoint responded but no profile could be collected; see pprof.log")), 0o644)
	case collected < len(operatorPprofArtifacts):
		_ = os.WriteFile(filepath.Join(podDir, "collection-failed.txt"),
			[]byte(operatorPprofPartialText(ns, pod.Name, collected, len(operatorPprofArtifacts))), 0o644)
		log.Warn("Collected %d/%d Go pprof artifacts from operator pod %s/%s (partial)",
			collected, len(operatorPprofArtifacts), ns, pod.Name)
	default:
		_ = os.WriteFile(filepath.Join(podDir, "pprof-analysis.txt"),
			[]byte(operatorPprofAnalysisText()), 0o644)
		log.Info("Collected %d/%d Go pprof artifacts from operator pod %s/%s",
			collected, len(operatorPprofArtifacts), ns, pod.Name)
	}
}

func probePprof(ctx context.Context, client *http.Client, baseURL string) error {
	cctx, cancel := context.WithTimeout(ctx, operatorPprofProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, http.MethodGet, baseURL+"/debug/pprof/", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /debug/pprof/ returned %s", resp.Status)
	}
	return nil
}

func fetchPprofArtifact(ctx context.Context, client *http.Client, url, dest string, binary bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s returned %s: %s", url, resp.Status, strings.TrimSpace(string(body)))
	}

	tmp := dest + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("writing profile: copy=%v close=%v", copyErr, closeErr)
	}
	if err := validatePprofPayload(tmp, binary); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// validatePprofPayload rejects empty bodies and, for binary artifacts, anything
// that is not a complete gzip stream. Go's pprof WriteTo emits gzip protobuf
// with empty Content-Encoding, so http.Client does not auto-decompress.
func validatePprofPayload(path string, binary bool) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Size() == 0 {
		return errors.New("empty response body")
	}
	if !binary {
		return nil
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("invalid gzip pprof data: %w", err)
	}
	defer func() { _ = zr.Close() }()

	if _, err := io.Copy(io.Discard, zr); err != nil {
		return fmt.Errorf("truncated or corrupt gzip pprof data: %w", err)
	}
	if err := zr.Close(); err != nil {
		return fmt.Errorf("truncated or corrupt gzip pprof data: %w", err)
	}
	return nil
}

func displayPprofAddress(addr string) string {
	if addr == "" {
		return "(not set)"
	}
	return addr
}

func operatorPprofNotEnabledText(ns string) string {
	return fmt.Sprintf(`Go pprof profiles were not collected from the RHDH Operator.

Namespace: %s

The operator does not have PPROF_BIND_ADDRESS set, so its pprof HTTP endpoint
is disabled. This is expected unless pprof has been explicitly enabled, and
must-gather exits normally.

To enable it (requires an operator image with PPROF_BIND_ADDRESS support,
RHIDP-15222):

  OLM (Subscription):
    oc -n %s edit subscription <subscription-name>
    # add under spec.config.env, keeping any existing entries:
    #   - name: PPROF_BIND_ADDRESS
    #     value: "%s"

  Non-OLM (install.yaml or Deployment):
    kubectl -n %s set env deployment/rhdh-operator PPROF_BIND_ADDRESS=%s

Use 127.0.0.1, not 0.0.0.0: the endpoint must stay on the pod loopback.
must-gather reaches it through a Kubernetes port-forward, so no Service,
Route, or NetworkPolicy change is needed.

The operator reads PPROF_BIND_ADDRESS only at startup. After setting it, wait
for the operator pod to be replaced (kubectl rollout status), then re-run:

  gather --with-heap-dumps

RBAC:
  - Helm chart: set gather.heapDump.enabled=true so the ServiceAccount may
    create pods/portforward (cluster-scoped RBAC is the chart default).
  - oc adm must-gather: the gather SA is typically already allowed to
    port-forward; no chart change is required.
`, ns, ns, operatorPprofDefaultAddress, ns, operatorPprofDefaultAddress)
}

func operatorPprofFailureText(ns, pod string, port int, depAddr, podAddr, reason string) string {
	var b strings.Builder
	b.WriteString("Go pprof collection failed for the RHDH Operator.\n\n")
	fmt.Fprintf(&b, "Namespace: %s\nPod: %s\n", ns, pod)
	if port > 0 {
		fmt.Fprintf(&b, "Port: %d\n", port)
	}
	fmt.Fprintf(&b, "Deployment %s: %s\n", operatorPprofEnv, displayPprofAddress(depAddr))
	fmt.Fprintf(&b, "Pod %s: %s\n", operatorPprofEnv, displayPprofAddress(podAddr))
	fmt.Fprintf(&b, "Reason: %s\n\n", reason)

	switch {
	case depAddr != "" && podAddr == "":
		b.WriteString("PPROF_BIND_ADDRESS is set on the Deployment but not on the running pod.\n")
		b.WriteString("The operator reads this value only at startup, so this pod predates the change.\n\n")
		b.WriteString("Restart the operator and re-run must-gather:\n\n")
		fmt.Fprintf(&b, "  kubectl -n %s rollout restart deployment/rhdh-operator\n", ns)
	case depAddr == "" && podAddr != "":
		b.WriteString("The running pod has PPROF_BIND_ADDRESS but the Deployment no longer does.\n")
		b.WriteString("The configuration may have changed without a rollout. Verify the address and\n")
		b.WriteString("restart the operator so the pod and the Deployment agree.\n")
	default:
		b.WriteString("PPROF_BIND_ADDRESS is set, but the endpoint did not answer.\n\n")
		b.WriteString("Common causes:\n")
		b.WriteString("  - The operator image predates pprof support (RHIDP-15222 / rhdh-operator PR #4249).\n")
		b.WriteString("    Older images ignore PPROF_BIND_ADDRESS.\n")
		b.WriteString("  - The configured host:port is wrong, or the port is not the one in use.\n")
		b.WriteString("  - The operator process failed to start its pprof listener; check the operator\n")
		b.WriteString("    logs (logs.txt / logs-previous.txt) for a listen error.\n")
		b.WriteString("  - The must-gather ServiceAccount cannot create pods/portforward in this\n")
		b.WriteString("    namespace (Helm: gather.heapDump.enabled=true; chart default scope is cluster).\n")
	}

	b.WriteString("\nThe endpoint is only reachable over loopback inside the pod; must-gather uses a\n")
	b.WriteString("Kubernetes port-forward. Successful profiles that were written before this failure\n")
	b.WriteString("(if any) are left in place — see pprof.log.\n")
	return b.String()
}

func operatorPprofPartialText(ns, pod string, collected, total int) string {
	return fmt.Sprintf(`Go pprof collection was only partially successful for the RHDH Operator.

Namespace: %s
Pod: %s
Collected: %d of %d artifacts

Some profile files may be present in this directory. See pprof.log for which
requests succeeded or failed, then re-run gather --with-heap-dumps if you need
a complete set.
`, ns, pod, collected, total)
}

func operatorPprofAnalysisText() string {
	return `Go pprof profiles were collected from the RHDH Operator.

Files:
  operator-heap.pb.gz      in-use heap allocations at capture time (GC forced with ?gc=1)
  operator-allocs.pb.gz    cumulative allocation samples
  operator-goroutine.txt   all goroutine stacks (debug=2)

Analyze with the Go toolchain:
  go tool pprof -top operator-heap.pb.gz
  go tool pprof -top -sample_index=inuse_space operator-heap.pb.gz
  go tool pprof -http=:8080 operator-heap.pb.gz
  less operator-goroutine.txt

Compare two captures:
  go tool pprof -top -diff_base=before/operator-heap.pb.gz after/operator-heap.pb.gz

The profiles describe the operator process at the moment of collection. If the
operator already restarted after an OOM kill, the pre-crash heap is gone; use
the previous-container logs in ../../logs-previous.txt for that incident.

Multi-replica: every replica is collected. Leader election means only the leader
runs the reconcile work, so start with the leader's profile; follower replicas
are comparatively idle. Identify the lease holder from the operator logs.
`
}

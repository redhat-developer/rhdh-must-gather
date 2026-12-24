package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"

	"github.com/redhat-developer/rhdh-must-gather/internal/collector"
	"github.com/redhat-developer/rhdh-must-gather/internal/kube"
	"github.com/redhat-developer/rhdh-must-gather/internal/log"
	"github.com/redhat-developer/rhdh-must-gather/internal/namespace"
	"github.com/redhat-developer/rhdh-must-gather/internal/obfuscate"
	"github.com/redhat-developer/rhdh-must-gather/internal/sanitize"
)

// collectorFailure records the name of a collector that did not complete
// successfully. Only the collector name (a fixed string from the registry)
// is stored; the raw error is logged separately and must not be written to
// the marker file, because the marker is written before sanitization and
// the error may contain cluster-specific details.
type collectorFailure struct {
	name string
}

// gatherIncompleteFile is the marker file name. The .txt extension ensures
// the sanitizer processes it (sanitize.Run only processes .yaml, .yml,
// .json, .txt, and .log files by extension).
const gatherIncompleteFile = "GATHER-INCOMPLETE.txt"

func runGather(cmd *cobra.Command, opts *gatherOptions) (err error) {
	log.Init()

	basePath := os.Getenv("BASE_COLLECTION_PATH")
	if basePath == "" {
		basePath = "/must-gather"
	}
	logLevel := os.Getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}

	if err = os.MkdirAll(basePath, 0o755); err != nil {
		return fmt.Errorf("creating output directory: %w", err)
	}

	workers, err := obfuscateWorkers()
	if err != nil {
		return err
	}
	skipObfuscation := workers == 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var interrupted atomic.Bool
	sanitizeStop := make(chan struct{})
	var kubeClient *kube.Client

	defer func() {
		log.Info("done with data collection. Now sanitizing data...")
		sanitize.Run(basePath, sanitizeStop)

		select {
		case <-sanitizeStop:
			log.Warn("Sanitization aborted by interrupt. Review carefully before sharing externally.")
			err = errors.Join(err, fmt.Errorf("sanitization aborted"))
		default:
			if skipObfuscation {
				log.Info("Obfuscation skipped (%s=0)", envObfuscateWorkers)
				break
			}
			log.Info("Obfuscating data...")
			clean := opts.cleanFunc
			if clean == nil {
				clean = runCleanSubprocess
			}
			if oerr := obfuscate.Run(context.Background(), kubeClient, basePath, resolveNamespaces(opts), clean); oerr != nil {
				log.Warn("Obfuscation failed: %v. Review carefully before sharing externally.", oerr)
			} else {
				log.Info("Post-processing complete")
			}
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		interrupted.Store(true)
		cancel()
		log.Warn("Interrupt requested, stopping after current step...")
		// A second signal during sanitization stops it immediately
		<-sigCh
		close(sanitizeStop)
		log.Warn("Second interrupt, aborting sanitization...")
	}()
	defer signal.Stop(sigCh)

	log.Info("Starting RHDH must-gather collection...")
	log.Info("Output directory: %s", basePath)
	log.Info("Log level: %s", logLevel)

	ver := getVersion()
	versionFile := filepath.Join(basePath, "version")
	if err = os.WriteFile(versionFile, []byte("rhdh-must-gather\n"+ver+"\n"), 0o644); err != nil {
		return fmt.Errorf("writing version file: %w", err)
	}

	newClient := opts.clientFactory
	if newClient == nil {
		newClient = kube.NewClient
	}
	kubeClient, err = newClient()
	if err != nil {
		return fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	since, sinceTime := resolveSince(opts)

	heapDumpMethod, err := resolveHeapDumpMethod(cmd, opts)
	if err != nil {
		return err
	}

	collectorCfg := &collector.Config{
		Client:            kubeClient,
		BasePath:          basePath,
		Interrupted:       &interrupted,
		WithSecrets:       opts.withSecrets,
		WithHeapDumps:     opts.withHeapDumps,
		Since:             since,
		SinceTime:         sinceTime,
		TargetNamespaces:  resolveNamespaces(opts),
		HeapDumpMethod:    heapDumpMethod,
		HeapDumpInstances: resolveHeapDumpInstances(opts),
	}

	scripts := buildScriptList(cmd)
	log.Info("running the following collectors: %s", strings.Join(scripts, " "))

	if opts.withSecrets {
		log.Warn("Secret collection enabled - sensitive data will be included (and sanitized)")
	} else {
		log.Info("Secret collection disabled by default (use --with-secrets to enable)")
	}
	if opts.withHeapDumps {
		heapTimeout := getEnvDefault("HEAP_DUMP_TIMEOUT", "600")
		if collectorCfg.HeapDumpInstances != "" {
			log.Warn("Heap dump collection enabled (method: %s, timeout: %ss, instances: %s)",
				collectorCfg.HeapDumpMethod, heapTimeout, collectorCfg.HeapDumpInstances)
		} else {
			log.Warn("Heap dump collection enabled (method: %s, timeout: %ss, all instances)",
				collectorCfg.HeapDumpMethod, heapTimeout)
		}
		log.Warn("Heap snapshots block the Node.js event loop. Pods with short liveness probe timeouts may restart.")
		log.Warn("Consider increasing failureThreshold or timeoutSeconds on liveness probes before collecting.")
		pprofTimeout := getEnvDefault("OPERATOR_PPROF_TIMEOUT", "60")
		log.Info("Operator Go pprof: per-profile timeout %ss (readiness probe capped at 10s); requires PPROF_BIND_ADDRESS on the operator (skipped with guidance when unset).", pprofTimeout)
	}
	if len(collectorCfg.TargetNamespaces) > 0 {
		log.Info("Limiting collection to namespaces: %s", strings.Join(collectorCfg.TargetNamespaces, ", "))
	}

	var failures []collectorFailure
	for _, name := range scripts {
		if interrupted.Load() {
			break
		}
		// buildScriptList only emits names taken from the collector registry, so
		// the lookup cannot miss; TestRegistryIntegrity keeps that invariant.
		c, _ := collector.Get(name)
		log.Info("running %s", c.Name())
		runErr := c.Run(ctx, collectorCfg)
		// Best-effort sub-collections (writeCollectError and
		// per-namespace list loops) record failures on the shared config
		// instead of returning them. Drain the record now so every
		// failure is attributed to the collector that just ran.
		recorded := collectorCfg.DrainFailures()
		if runErr != nil || len(recorded) > 0 {
			log.Warn("Failed to run %s: %v, continuing with next collector...",
				c.Name(), errors.Join(append([]error{runErr}, recorded...)...))
			failures = append(failures, collectorFailure{name: c.Name()})
		}
	}

	if !interrupted.Load() {
		collectPodLogs(ctx, kubeClient, basePath)
	}

	// Write a GATHER-INCOMPLETE marker before sanitization so it becomes part
	// of the bundle and is processed by the sanitizer (which handles .txt
	// files). The marker contains only fixed strings — collector names from
	// the registry — never raw error text.
	if len(failures) > 0 || interrupted.Load() {
		writeGatherIncomplete(basePath, failures, interrupted.Load())
	} else if rerr := os.Remove(filepath.Join(basePath, gatherIncompleteFile)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		// A fully successful run clears a marker left by an earlier
		// partial run in the same output directory. Removal happens only
		// here, after collection completed: a run that fails during
		// setup returns above and leaves the previous marker in place,
		// so an existing partial bundle keeps its warning.
		log.Warn("Failed to remove stale %s: %v", gatherIncompleteFile, rerr)
	}

	// The process exits 0 even on partial collection because both
	// consumer paths skip data retrieval on a non-zero container exit:
	//
	//  - Helm chart (redhat-developer/rhdh-chart): the gather binary runs
	//    as an init container in a Deployment (implicit restartPolicy:
	//    Always), so a non-zero exit causes CrashLoopBackOff and prevents
	//    the data-holder container from starting.
	//
	//  - oc adm must-gather (openshift/oc): waitForGatherToComplete
	//    returns a CodeExitError on non-zero, and processNextWorkItem
	//    propagates it without calling copyFilesFromPod, so the gathered
	//    data is never copied to the host.
	//
	// The GATHER-INCOMPLETE.txt marker is the signal for downstream
	// tooling; changing the exit code requires coordinated consumer work.
	return nil
}

// writeGatherIncomplete writes a GATHER-INCOMPLETE.txt marker file at the
// bundle root. The file lists which collectors failed (by their registered
// name only) and whether collection was interrupted. Only fixed strings
// appear in the marker; raw error text is logged separately and never
// written here, because the marker is created before sanitization.
func writeGatherIncomplete(basePath string, failures []collectorFailure, wasInterrupted bool) {
	path := filepath.Join(basePath, gatherIncompleteFile)

	var sb strings.Builder
	sb.WriteString("RHDH must-gather collection was incomplete.\n\n")

	if wasInterrupted {
		sb.WriteString("Collection was interrupted by signal.\n\n")
	}

	if len(failures) > 0 {
		fmt.Fprintf(&sb, "Failed collectors (%d):\n", len(failures))
		for _, f := range failures {
			fmt.Fprintf(&sb, "  - %s\n", f.name)
		}
		sb.WriteString("\nSee gather logs for error details.\n")
	}

	if werr := os.WriteFile(path, []byte(sb.String()), 0o644); werr != nil {
		log.Warn("Failed to write %s marker: %v", gatherIncompleteFile, werr)
		return
	}
	log.Warn("Wrote %s marker to %s", gatherIncompleteFile, path)
}

var serviceAccountNSFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// collectPodLogs collects logs from the must-gather pod itself when running
// inside a pod (replaces logs.sh).
func collectPodLogs(ctx context.Context, client *kube.Client, basePath string) {
	nsFile := serviceAccountNSFile
	nsBytes, err := os.ReadFile(nsFile)
	if err != nil {
		return
	}
	ns := strings.TrimSpace(string(nsBytes))
	podName := os.Getenv("POD_NAME")
	if podName == "" {
		return
	}

	log.Info("Collecting must-gather pod logs...")
	timestamps := true
	req := client.Clientset.CoreV1().Pods(ns).GetLogs(podName, &corev1.PodLogOptions{
		Container:  "gather",
		Timestamps: timestamps,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		log.Warn("Failed to collect must-gather pod logs: %v", err)
		return
	}
	defer func() { _ = stream.Close() }()

	destPath := filepath.Join(basePath, "must-gather.log")
	tmpPath := destPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		log.Warn("Failed to create must-gather log file: %v", err)
		return
	}
	_, copyErr := io.Copy(f, stream)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		log.Warn("Failed to write must-gather pod logs: copy=%v close=%v", copyErr, closeErr)
		return
	}
	_ = os.Rename(tmpPath, destPath)
}

// resolveSince returns the since duration and sinceTime string. CLI flags
// take precedence as a group: if either flag is set, both env vars are
// ignored. Otherwise both env vars are read. The env vars MUST_GATHER_SINCE
// and MUST_GATHER_SINCE_TIME are set by "oc adm must-gather --since=..." when
// running inside a must-gather pod.
func resolveSince(opts *gatherOptions) (time.Duration, string) {
	since := opts.since
	sinceTime := opts.sinceTime

	// CLI flags were validated in PreRunE; if either is set, use only CLI.
	// Otherwise fall back to env vars.
	if since == "" && sinceTime == "" {
		since = os.Getenv("MUST_GATHER_SINCE")
		sinceTime = os.Getenv("MUST_GATHER_SINCE_TIME")
	}

	// Env vars may conflict; pick since over since-time if both are set.
	if since != "" && sinceTime != "" {
		log.Warn("Both MUST_GATHER_SINCE and MUST_GATHER_SINCE_TIME are set; using MUST_GATHER_SINCE")
		sinceTime = ""
	}

	var d time.Duration
	if since != "" {
		parsed, err := time.ParseDuration(since)
		if err != nil {
			log.Warn("Ignoring invalid since value %q: %v", since, err)
		} else if parsed <= 0 {
			log.Warn("Ignoring since value %q: must be a positive duration", since)
		} else if parsed < time.Second {
			log.Warn("Ignoring since value %q: must be at least 1s", since)
		} else {
			d = parsed
			log.Info("Log collection limited to last %s", d)
		}
	}
	if sinceTime != "" {
		if _, err := time.Parse(time.RFC3339, sinceTime); err == nil {
			log.Info("Log collection limited to logs after %s", sinceTime)
		} else {
			log.Warn("Ignoring invalid since-time value %q: %v", sinceTime, err)
			sinceTime = ""
		}
	}
	return d, sinceTime
}

func resolveNamespaces(opts *gatherOptions) []string {
	raw := opts.namespaces
	if raw == "" {
		raw = os.Getenv("RHDH_TARGET_NAMESPACES")
	}
	return namespace.ParseNamespaces(raw)
}

func resolveHeapDumpMethod(cmd *cobra.Command, opts *gatherOptions) (string, error) {
	var method string
	if cmd.Flags().Changed("heap-dump-method") {
		method = opts.heapDumpMethod
	} else if m := os.Getenv("RHDH_HEAP_DUMP_METHOD"); m != "" {
		method = m
	} else {
		method = opts.heapDumpMethod
	}
	if method != "inspector" && method != "sigusr2" {
		return "", fmt.Errorf("heap-dump-method must be 'inspector' or 'sigusr2', got %q", method)
	}
	return method, nil
}

func resolveHeapDumpInstances(opts *gatherOptions) string {
	if opts.heapDumpInstances != "" {
		return opts.heapDumpInstances
	}
	return os.Getenv("RHDH_HEAP_DUMP_INSTANCES")
}

func getEnvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

package collector

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/redhat-developer/rhdh-must-gather/internal/kube"
	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

// ResolveNamespaces returns the namespaces this run should collect from:
// the --namespaces targets when set, otherwise the union of auto-detected
// RHDH namespaces (Helm releases, standalone deployments, operator
// deployments, Backstage CRs) plus the orchestrator's
// detected-namespaces.txt artifact, which is why collectors consuming the
// result must run after the orchestrator collector.
//
// A complete resolution is memoized on the Config: detection runs at most
// once per run and every collector sees the same list. When a detection step
// fails, the incomplete result is returned but NOT memoized, so the next
// consumer retries it — successful listings stay memoized across attempts,
// only the failed ones are re-issued. Callers must not mutate the returned
// slice.
func (c *Config) ResolveNamespaces(ctx context.Context) []string {
	c.nsMu.Lock()
	defer c.nsMu.Unlock()
	if c.nsResolved {
		return c.nsCache
	}
	namespaces, degraded := c.resolveNamespaces(ctx)
	if !degraded {
		c.nsCache = namespaces
		c.nsResolved = true
	}
	return namespaces
}

// writeNoNamespaces records the degraded "nothing detected" case in the
// given collector's output directory.
func writeNoNamespaces(outDir string) {
	log.Warn("No RHDH deployments or orchestrator components found in cluster")
	_ = os.MkdirAll(outDir, 0o755)
	_ = os.WriteFile(filepath.Join(outDir, "no-namespaces.txt"),
		[]byte("No namespaces detected\n"), 0o644)
}

func (c *Config) resolveNamespaces(ctx context.Context) ([]string, bool) {
	targetNS := c.Namespaces()
	if len(targetNS) > 0 {
		log.Info("Inspecting targeted namespaces: %s", strings.Join(targetNS, ", "))
		return targetNS, false
	}

	log.Info("Auto-detecting namespaces with RHDH deployments...")
	nsSet := make(map[string]struct{})
	degraded := false

	// A failed listing makes the result incomplete, so it is not memoized
	// and the next consumer retries; unavailability guards (no Helm config,
	// no dynamic client, no rhdh.redhat.com API group) are normal cluster
	// states, not failures.
	for _, detect := range []func(context.Context, *Config, map[string]struct{}) error{
		detectHelmNamespaces,
		detectStandaloneNamespaces,
		detectOperatorNamespaces,
		detectCRNamespaces,
	} {
		if err := detect(ctx, c, nsSet); err != nil {
			degraded = true
			log.Warn("%v; namespace detection is incomplete and will be retried by the next collector", err)
		}
	}
	addOrchestratorNamespaces(c, nsSet)

	namespaces := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	return namespaces, degraded
}

// detectHelmNamespaces adds the namespaces of RHDH Helm releases. A missing
// Helm configuration is a normal cluster state, not a failure.
func detectHelmNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) error {
	if cfg.HelmConfigFactory == nil && (cfg.Client == nil || cfg.Client.Config == nil) {
		return nil
	}
	actionCfg, err := cfg.helmActionConfig("")
	if err != nil {
		return nil
	}
	refs, err := cfg.rhdhHelmReleaseRefs(ctx, actionCfg)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		nsSet[ref.namespace] = struct{}{}
	}
	return nil
}

// detectStandaloneNamespaces adds namespaces holding Helm-managed
// deployments that look like RHDH. The must-gather exclusion keeps a
// Helm-deployed must-gather from being counted as an RHDH deployment,
// matching the Helm collector.
func detectStandaloneNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) error {
	deps, err := cfg.clusterHelmDeployments(ctx)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		if isRHDHHelmWorkload(dep.Labels, dep.Spec.Template.Spec) && !isMustGatherName(dep.Name) {
			nsSet[dep.Namespace] = struct{}{}
		}
	}
	return nil
}

// detectOperatorNamespaces adds namespaces holding the RHDH operator
// deployment.
func detectOperatorNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) error {
	deps, err := cfg.clusterOperatorDeployments(ctx)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		nsSet[dep.Namespace] = struct{}{}
		log.Info("Auto-detected RHDH operator namespace: %s", dep.Namespace)
	}
	return nil
}

// detectCRNamespaces adds namespaces holding Backstage CRs. A missing
// dynamic client or an absent rhdh.redhat.com API group is a normal cluster
// state (e.g. no operator installed), not a failure; a failed discovery
// request is transient and surfaces so the resolution is retried.
func detectCRNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) error {
	dynClient := cfg.Client.Dynamic
	if dynClient == nil {
		return nil
	}
	version, err := cfg.Client.PreferredVersion("rhdh.redhat.com")
	switch {
	case errors.Is(err, kube.ErrAPIGroupNotFound):
		return nil
	case err != nil:
		return err
	}
	gvr := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: version, Resource: "backstages",
	}
	crs, err := cfg.clusterBackstageCRs(ctx, gvr)
	if err != nil {
		return err
	}
	for _, cr := range crs {
		nsSet[cr.GetNamespace()] = struct{}{}
	}
	return nil
}

// addOrchestratorNamespaces merges the orchestrator collector's
// detected-namespaces.txt artifact into nsSet. The file is absent when the
// orchestrator collector was skipped or failed; that is a normal degraded
// case, so a missing file is a silent no-op.
func addOrchestratorNamespaces(cfg *Config, nsSet map[string]struct{}) {
	nsFile := filepath.Join(cfg.BasePath, "orchestrator", "detected-namespaces.txt")
	f, err := os.Open(nsFile)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	log.Info("Adding orchestrator-related namespaces to inspection...")
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		ns := strings.TrimSpace(scanner.Text())
		if ns == "" {
			continue
		}
		if _, exists := nsSet[ns]; !exists {
			nsSet[ns] = struct{}{}
			log.Info("Added orchestrator namespace: %s", ns)
		}
	}
}

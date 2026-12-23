package collector

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

// ResolveNamespaces returns the namespaces this run should collect from:
// the --namespaces targets when set, otherwise the union of auto-detected
// RHDH namespaces (Helm releases, standalone deployments, operator
// deployments, Backstage CRs) plus the orchestrator's
// detected-namespaces.txt artifact, which is why collectors consuming the
// result must run after the orchestrator collector.
//
// The result is memoized on the Config: detection runs at most once per run
// and every collector sees the same list. Callers must not mutate the
// returned slice.
func (c *Config) ResolveNamespaces(ctx context.Context) []string {
	c.nsOnce.Do(func() { c.nsCache = c.resolveNamespaces(ctx) })
	return c.nsCache
}

func (c *Config) resolveNamespaces(ctx context.Context) []string {
	targetNS := c.Namespaces()
	if len(targetNS) > 0 {
		log.Info("Inspecting targeted namespaces: %s", strings.Join(targetNS, ", "))
		return targetNS
	}

	log.Info("Auto-detecting namespaces with RHDH deployments...")
	nsSet := make(map[string]struct{})

	detectHelmNamespaces(ctx, c, nsSet)
	detectStandaloneNamespaces(ctx, c, nsSet)
	detectOperatorNamespaces(ctx, c, nsSet)
	detectCRNamespaces(ctx, c, nsSet)
	addOrchestratorNamespaces(c, nsSet)

	namespaces := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	return namespaces
}

func detectHelmNamespaces(_ context.Context, cfg *Config, nsSet map[string]struct{}) {
	if cfg.HelmConfigFactory == nil && (cfg.Client == nil || cfg.Client.Config == nil) {
		return
	}
	actionCfg, err := cfg.helmActionConfig("")
	if err != nil {
		return
	}
	listAction := action.NewList(actionCfg)
	listAction.AllNamespaces = true

	releases, err := listAction.Run()
	if err != nil {
		return
	}

	for _, rel := range releases {
		acc, aErr := release.NewAccessor(rel)
		if aErr != nil {
			continue
		}
		chartName := strings.ToLower(chartNameFromAccessor(acc))
		if strings.Contains(chartName, "backstage") || strings.Contains(chartName, "rhdh") || strings.Contains(chartName, "developer-hub") {
			nsSet[acc.Namespace()] = struct{}{}
		}
	}
}

func detectStandaloneNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) {
	client := cfg.Client.Clientset
	deps, err := client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/managed-by=Helm",
	})
	if err != nil {
		return
	}

	rdhPattern := []string{"backstage", "rhdh", "developer-hub"}
	imagePattern := []string{"quay.io/rhdh", "registry.redhat.io/rhdh", "ghcr.io/backstage/backstage"}

	for _, dep := range deps.Items {
		labels := dep.Labels
		if matchesAnyPattern(labels["helm.sh/chart"], rdhPattern) ||
			matchesAnyPattern(labels["app.kubernetes.io/name"], rdhPattern) ||
			matchesAnyPattern(labels["app.kubernetes.io/instance"], rdhPattern) ||
			containsImagePattern(dep.Spec.Template.Spec.Containers, imagePattern) ||
			containsImagePattern(dep.Spec.Template.Spec.InitContainers, imagePattern) {
			nsSet[dep.Namespace] = struct{}{}
		}
	}
}

func detectOperatorNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) {
	client := cfg.Client.Clientset
	deps, err := client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{
		LabelSelector: "app=rhdh-operator",
	})
	if err != nil {
		return
	}
	for _, dep := range deps.Items {
		nsSet[dep.Namespace] = struct{}{}
		log.Info("Auto-detected RHDH operator namespace: %s", dep.Namespace)
	}
}

func detectCRNamespaces(ctx context.Context, cfg *Config, nsSet map[string]struct{}) {
	dynClient := cfg.Client.Dynamic
	if dynClient == nil {
		return
	}
	version, err := cfg.Client.PreferredVersion("rhdh.redhat.com")
	if err != nil {
		return
	}
	gvr := schema.GroupVersionResource{
		Group: "rhdh.redhat.com", Version: version, Resource: "backstages",
	}
	crs, err := dynClient.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	for _, cr := range crs.Items {
		nsSet[cr.GetNamespace()] = struct{}{}
	}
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

func matchesAnyPattern(value string, patterns []string) bool {
	lower := strings.ToLower(value)
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func containsImagePattern(containers []corev1.Container, patterns []string) bool {
	for _, c := range containers {
		lower := strings.ToLower(c.Image)
		for _, p := range patterns {
			if strings.Contains(lower, p) {
				return true
			}
		}
	}
	return false
}

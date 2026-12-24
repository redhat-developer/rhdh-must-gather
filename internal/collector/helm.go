package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/kubectl/pkg/cmd/get"

	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/release"
	releasev1 "helm.sh/helm/v4/pkg/release/v1"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

var _ Collector = (*Helm)(nil)

type Helm struct{}

func (h *Helm) Name() string { return "helm" }

const helmTimestampLayout = "2006-01-02 15:04:05.999999999 -0700 MST"

func (h *Helm) Run(ctx context.Context, cfg *Config) error {
	log.Info("Starting Helm data collection...")
	helmDir := filepath.Join(cfg.BasePath, "helm")
	_ = os.MkdirAll(helmDir, 0o755)

	processedNS := make(map[string]bool)
	processedWorkloads := make(map[string]bool)

	// Phase 1: Native Helm releases
	log.Info("Phase 1: Detecting native Helm releases...")
	totalNative := h.gatherNativeReleases(ctx, cfg, helmDir, processedNS, processedWorkloads)

	// Phase 2: Standalone Helm deployments
	log.Info("Phase 2: Detecting standalone Helm deployments...")
	totalStandalone := h.gatherStandaloneDeployments(ctx, cfg, helmDir, processedNS, processedWorkloads)

	if totalNative == 0 && totalStandalone == 0 {
		log.Warn("No RHDH-related Helm releases found (native or standalone)")
		_ = os.WriteFile(filepath.Join(helmDir, "no-releases.txt"),
			[]byte("No RHDH-related Helm releases found (native or standalone)\n"), 0o644)
	}

	log.Success("Helm data collection completed. Found: %d native release(s), %d standalone deployment(s)", totalNative, totalStandalone)
	return nil
}

func (h *Helm) gatherNativeReleases(ctx context.Context, cfg *Config, helmDir string, processedNS map[string]bool, processedWorkloads map[string]bool) int {
	actionCfg, err := cfg.helmActionConfig("")
	if err != nil {
		log.Warn("Failed to initialize Helm action config: %v", err)
		_ = os.WriteFile(filepath.Join(helmDir, "all-rhdh-releases.txt"),
			[]byte(fmt.Sprintf("Failed to initialize Helm: %v\n", err)), 0o644)
		return 0
	}

	// The collector lists full releases on its own instead of sharing a
	// memoized listing with detection: full release objects (chart, manifest,
	// values) must stay garbage-collectable once this collector finishes. A
	// successful cluster-wide listing is shared with namespace detection as
	// small refs before the full objects go out of scope; a scoped listing is
	// not, because it does not cover the cluster.
	listAction := action.NewList(actionCfg)
	listAction.AllNamespaces = true
	if ns := cfg.Namespaces(); ns != nil {
		listAction.AllNamespaces = false
	}

	allReleases, err := listAction.Run()
	if err != nil {
		log.Warn("Failed to list Helm releases: %v", err)
		cfg.writeCollectError(filepath.Join(helmDir, "all-rhdh-releases.txt"), "helm list", err)
		return 0
	}
	if listAction.AllNamespaces {
		cfg.warmHelmReleaseRefs(allReleases)
	}

	var rhdhReleases []release.Accessor
	for _, rel := range allReleases {
		acc, err := release.NewAccessor(rel)
		if err != nil {
			continue
		}
		chartName := chartNameFromAccessor(acc)
		if isRHDHName(chartName) && !isMustGatherName(chartName) {
			if cfg.ShouldInclude(acc.Namespace()) {
				rhdhReleases = append(rhdhReleases, acc)
			}
		}
	}

	h.writeReleasesTable(filepath.Join(helmDir, "all-rhdh-releases.txt"), rhdhReleases)
	h.writeReleasesJSON(filepath.Join(helmDir, "all-rhdh-releases.json"), rhdhReleases)

	if len(rhdhReleases) == 0 {
		log.Info("No native Helm releases found, will check for standalone Helm deployments...")
		return 0
	}

	// Collect namespace data for release namespaces
	for _, acc := range rhdhReleases {
		ns := acc.Namespace()
		if processedNS[ns] {
			continue
		}
		log.Info("--> Processing namespace %s containing at least one Helm release", ns)
		nsDir := filepath.Join(helmDir, "releases", "ns="+ns)
		_ = os.MkdirAll(nsDir, 0o755)
		CollectNamespaceData(ctx, cfg, ns, nsDir, cfg.WithSecrets)
		processedNS[ns] = true
	}

	// Process each release
	for _, acc := range rhdhReleases {
		ns := acc.Namespace()
		name := acc.Name()
		log.Info("--> Processing Helm release %s in namespace %s", name, ns)

		releaseDir := filepath.Join(helmDir, "releases", "ns="+ns, name)
		_ = os.MkdirAll(releaseDir, 0o755)

		h.collectReleaseData(ctx, cfg, ns, name, releaseDir, processedWorkloads)
	}

	return len(rhdhReleases)
}

func (h *Helm) collectReleaseData(ctx context.Context, cfg *Config, ns, name, releaseDir string, processedWorkloads map[string]bool) {
	nsCfg, err := cfg.helmActionConfig(ns)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "error.txt"), "init helm config for "+ns, err)
		return
	}

	// Get values
	getValues := action.NewGetValues(nsCfg)
	vals, err := getValues.Run(name)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "values.yaml"), "helm get values "+name, err)
	} else {
		writeResource(filepath.Join(releaseDir, "values.yaml"), vals)
	}

	getValuesAll := action.NewGetValues(nsCfg)
	getValuesAll.AllValues = true
	allVals, err := getValuesAll.Run(name)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "all-values.yaml"), "helm get values --all "+name, err)
	} else {
		writeResource(filepath.Join(releaseDir, "all-values.yaml"), allVals)
	}

	// Get release (manifest, hooks, notes)
	getRel := action.NewGet(nsCfg)
	rel, err := getRel.Run(name)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "manifest.yaml"), "helm get "+name, err)
		cfg.writeCollectError(filepath.Join(releaseDir, "hooks.yaml"), "helm get "+name, err)
		cfg.writeCollectError(filepath.Join(releaseDir, "notes.txt"), "helm get "+name, err)
	} else {
		relAcc, err := release.NewAccessor(rel)
		if err != nil {
			cfg.writeCollectError(filepath.Join(releaseDir, "manifest.yaml"), "access release "+name, err)
			return
		}

		manifest := relAcc.Manifest()
		if !cfg.WithSecrets {
			manifest = filterSecretsFromYAML(manifest)
		}
		_ = os.WriteFile(filepath.Join(releaseDir, "manifest.yaml"), []byte(manifest), 0o644)

		hooks := relAcc.Hooks()
		var hookManifests []string
		for _, hook := range hooks {
			hookAcc, err := release.NewHookAccessor(hook)
			if err != nil {
				continue
			}
			hookManifests = append(hookManifests, hookAcc.Manifest())
		}
		hooksContent := strings.Join(hookManifests, "\n---\n")
		if !cfg.WithSecrets {
			hooksContent = filterSecretsFromYAML(hooksContent)
		}
		_ = os.WriteFile(filepath.Join(releaseDir, "hooks.yaml"), []byte(hooksContent), 0o644)

		notes := relAcc.Notes()
		_ = os.WriteFile(filepath.Join(releaseDir, "notes.txt"), []byte(notes), 0o644)

		// Collect every Deployment rendered by the release. The Deployment
		// containing backstage-backend is the primary RHDH workload; all others
		// are release dependencies such as Intelligent Assistant's OKP.
		deployNames, stsName := extractWorkloadNames(manifest)
		deployments := make([]*appsv1.Deployment, 0, len(deployNames))
		for _, deployName := range deployNames {
			dep, err := cfg.Client.Clientset.AppsV1().Deployments(ns).Get(ctx, deployName, metav1.GetOptions{})
			if err != nil {
				log.Warn("Failed to get deployment %s/%s: %v", ns, deployName, err)
				continue
			}
			deployments = append(deployments, dep)
		}

		primary := selectPrimaryDeployment(deployments)
		if primary != nil && !deploymentHasContainer(primary, backstageContainer) {
			log.Warn("No Deployment with a %s container found; using %s as the primary workload", backstageContainer, primary.Name)
		}

		for _, dep := range deployments {
			var outDir string
			skipAppData := true
			switch {
			case dep == primary:
				outDir = filepath.Join(releaseDir, "deployment")
				skipAppData = false
			case deploymentHasContainer(dep, okpContainer):
				outDir = filepath.Join(releaseDir, "okp-deployment")
				log.Info("    --> Collecting OKP Deployment: %s", dep.Name)
			default:
				outDir = filepath.Join(releaseDir, "dependencies", dep.Name)
				log.Info("    --> Collecting Helm dependency Deployment: %s", dep.Name)
			}

			ref := WorkloadRef{
				Namespace:    ns,
				Name:         dep.Name,
				Kind:         KindDeployment,
				InstanceName: name,
				SkipAppData:  skipAppData,
			}
			if err := CollectWorkload(ctx, cfg, ref, outDir); err != nil {
				log.Warn("Failed to collect workload %s/%s: %v", ns, dep.Name, err)
			}
			processedWorkloads[workloadKey(KindDeployment, ns, dep.Name)] = true
		}
		if stsName != "" {
			if err := CollectDBStatefulSet(ctx, cfg, ns, stsName, releaseDir); err != nil {
				log.Warn("Failed to collect DB statefulset: %v", err)
			}
			processedWorkloads[workloadKey(KindStatefulSet, ns, stsName)] = true
		}
	}

	// History
	histAction := action.NewHistory(nsCfg)
	histReleases, err := histAction.Run(name)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "history.txt"), "helm history "+name, err)
	} else {
		h.writeHistoryText(filepath.Join(releaseDir, "history.txt"), histReleases)
		writeResource(filepath.Join(releaseDir, "history.yaml"), h.historyToMap(histReleases))
	}

	// Status
	statusAction := action.NewStatus(nsCfg)
	statusAction.ShowResourcesTable = true
	statusRel, err := statusAction.Run(name)
	if err != nil {
		cfg.writeCollectError(filepath.Join(releaseDir, "status.txt"), "helm status "+name, err)
	} else {
		statusAcc, err := release.NewAccessor(statusRel)
		if err == nil {
			_ = os.WriteFile(filepath.Join(releaseDir, "status.txt"),
				[]byte(formatReleaseStatus(statusAcc, statusRel)), 0o644)
		}
	}
}

func (h *Helm) gatherStandaloneDeployments(ctx context.Context, cfg *Config, helmDir string, processedNS map[string]bool, processedWorkloads map[string]bool) int {
	standaloneDir := filepath.Join(helmDir, "standalone")
	client := cfg.Client.Clientset

	// The cluster-wide deployment listing is shared with namespace
	// auto-detection; a scoped listing (--namespaces) is this collector's
	// own. StatefulSets have no second consumer and are always listed here.
	var allDeps []appsv1.Deployment
	var allSTS []appsv1.StatefulSet
	if cfg.Namespaces() == nil {
		deps, dErr := cfg.clusterHelmDeployments(ctx)
		if dErr != nil {
			log.Warn("Failed to list Helm-managed deployments: %v", dErr)
		}
		allDeps = deps
		sts, sErr := client.AppsV1().StatefulSets("").List(ctx, metav1.ListOptions{LabelSelector: helmManagedByLabel})
		if sErr != nil {
			log.Warn("Failed to list Helm-managed statefulsets: %v", sErr)
		} else {
			allSTS = sts.Items
		}
	} else {
		// listScoped warns and skips per-namespace failures itself, so it
		// never returns an error in the scoped branch.
		allDeps, _ = listScoped(ctx, cfg, "deployments", func(ctx context.Context, ns string) ([]appsv1.Deployment, error) {
			deps, err := client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{LabelSelector: helmManagedByLabel})
			if err != nil {
				return nil, err
			}
			return deps.Items, nil
		})
		allSTS, _ = listScoped(ctx, cfg, "statefulsets", func(ctx context.Context, ns string) ([]appsv1.StatefulSet, error) {
			sts, err := client.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{LabelSelector: helmManagedByLabel})
			if err != nil {
				return nil, err
			}
			return sts.Items, nil
		})
	}

	type standaloneInstance struct {
		namespace string
		instance  string
		primary   string
		kind      WorkloadKind
	}

	type instanceKey struct {
		namespace string
		instance  string
	}
	seen := make(map[instanceKey]bool)
	var instances []standaloneInstance

	for _, dep := range allDeps {
		if !isRHDHHelmWorkload(dep.Labels, dep.Spec.Template.Spec) || isMustGatherName(dep.Name) || deploymentHasContainer(&dep, okpContainer) {
			continue
		}
		if processedWorkloads[workloadKey(KindDeployment, dep.Namespace, dep.Name)] || !cfg.ShouldInclude(dep.Namespace) {
			continue
		}
		inst := dep.Labels["app.kubernetes.io/instance"]
		if inst == "" {
			inst = dep.Name
		}
		ik := instanceKey{dep.Namespace, inst}
		if seen[ik] {
			continue
		}
		seen[ik] = true
		instances = append(instances, standaloneInstance{dep.Namespace, inst, dep.Name, KindDeployment})
	}

	for _, sts := range allSTS {
		if !isRHDHHelmWorkload(sts.Labels, sts.Spec.Template.Spec) || isMustGatherName(sts.Name) {
			continue
		}
		if processedWorkloads[workloadKey(KindStatefulSet, sts.Namespace, sts.Name)] || !cfg.ShouldInclude(sts.Namespace) {
			continue
		}
		inst := sts.Labels["app.kubernetes.io/instance"]
		if inst == "" {
			inst = sts.Name
		}
		ik := instanceKey{sts.Namespace, inst}
		if seen[ik] {
			continue
		}
		seen[ik] = true
		instances = append(instances, standaloneInstance{sts.Namespace, inst, sts.Name, KindStatefulSet})
	}

	if len(instances) == 0 {
		log.Debug("No additional RHDH workloads found via standalone deployment detection")
		return 0
	}

	log.Info("Found potential standalone RHDH deployments, filtering out already-processed ones...")
	count := 0

	for _, si := range instances {
		if processedWorkloads[workloadKey(si.kind, si.namespace, si.primary)] {
			continue
		}
		log.Info("--> Processing standalone Helm instance: %s in namespace %s (primary: %s)", si.instance, si.namespace, si.primary)
		count++

		wlDir := filepath.Join(standaloneDir, "ns="+si.namespace, si.instance)
		_ = os.MkdirAll(wlDir, 0o755)

		if !processedNS[si.namespace] {
			nsDir := filepath.Join(standaloneDir, "ns="+si.namespace)
			_ = os.MkdirAll(nsDir, 0o755)
			CollectNamespaceData(ctx, cfg, si.namespace, nsDir, cfg.WithSecrets)
			processedNS[si.namespace] = true
		}

		h.writeStandaloneNote(filepath.Join(wlDir, "standalone-note.txt"), si.namespace, si.instance)
		h.writeHelmMetadata(ctx, cfg, si.namespace, si.primary, si.kind, filepath.Join(wlDir, "helm-metadata.txt"))

		ref := WorkloadRef{Namespace: si.namespace, Name: si.primary, Kind: si.kind, InstanceName: si.instance}
		subDir := "deployment"
		if si.kind == KindStatefulSet {
			subDir = "statefulset"
		}
		if err := CollectWorkload(ctx, cfg, ref, filepath.Join(wlDir, subDir)); err != nil {
			log.Warn("Failed to collect workload %s/%s: %v", si.namespace, si.primary, err)
		}

		h.collectDependentServices(ctx, cfg, si.namespace, si.primary, si.kind, wlDir, processedWorkloads)
		processedWorkloads[workloadKey(si.kind, si.namespace, si.primary)] = true
	}

	if count > 0 {
		log.Info("Standalone Helm deployments were found and collected in: %s", standaloneDir)

		releasesFile := filepath.Join(helmDir, "all-rhdh-releases.txt")
		f, err := os.OpenFile(releasesFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			var sb strings.Builder
			sb.WriteString("\n# Standalone Helm Deployments (detected via labels/images)\n")
			sb.WriteString("# =========================================================\n")
			for _, si := range instances {
				if processedWorkloads[workloadKey(si.kind, si.namespace, si.primary)] {
					fmt.Fprintf(&sb, "%s/%s (standalone)\n", si.namespace, si.instance)
				}
			}
			_, _ = f.WriteString(sb.String())
			_ = f.Close()
		}
	}

	return count
}

func (h *Helm) collectDependentServices(ctx context.Context, cfg *Config, ns, mainName string, mainKind WorkloadKind, wlDir string, processedWorkloads map[string]bool) {
	client := cfg.Client.Clientset

	var instanceLabel string
	switch mainKind {
	case KindDeployment:
		dep, err := client.AppsV1().Deployments(ns).Get(ctx, mainName, metav1.GetOptions{})
		if err == nil {
			instanceLabel = dep.Labels["app.kubernetes.io/instance"]
		}
	case KindStatefulSet:
		sts, err := client.AppsV1().StatefulSets(ns).Get(ctx, mainName, metav1.GetOptions{})
		if err == nil {
			instanceLabel = sts.Labels["app.kubernetes.io/instance"]
		}
	}

	if instanceLabel == "" {
		return
	}

	log.Debug("Looking for dependent services with instance=%s in namespace %s", instanceLabel, ns)
	selector := "app.kubernetes.io/managed-by=Helm,app.kubernetes.io/instance=" + instanceLabel

	deps, _ := client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if deps != nil {
		for _, dep := range deps.Items {
			if dep.Name == mainName || processedWorkloads[workloadKey(KindDeployment, ns, dep.Name)] {
				continue
			}
			if deploymentHasContainer(&dep, okpContainer) {
				log.Info("    --> Collecting OKP Deployment: %s", dep.Name)
				ref := WorkloadRef{
					Namespace:    ns,
					Name:         dep.Name,
					Kind:         KindDeployment,
					InstanceName: instanceLabel,
					SkipAppData:  true,
				}
				if err := CollectWorkload(ctx, cfg, ref, filepath.Join(wlDir, "okp-deployment")); err != nil {
					log.Warn("Failed to collect OKP workload %s/%s: %v", ns, dep.Name, err)
				}
			} else {
				log.Info("    --> Collecting dependent service: %s (Deployment)", dep.Name)
				depDir := filepath.Join(wlDir, "dependencies", dep.Name)
				_ = os.MkdirAll(depDir, 0o755)
				writeResource(filepath.Join(depDir, "deployment.yaml"), &dep)
				describeResource(ctx, cfg, filepath.Join(depDir, "deployment.describe.txt"), "deployment", ns, dep.Name)
				h.collectDependentLogs(ctx, cfg, ns, dep.Name, instanceLabel, &dep.Spec.Selector.MatchLabels, depDir)
			}
			processedWorkloads[workloadKey(KindDeployment, ns, dep.Name)] = true
		}
	}

	stsList, _ := client.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if stsList != nil {
		for _, sts := range stsList.Items {
			if sts.Name == mainName || processedWorkloads[workloadKey(KindStatefulSet, ns, sts.Name)] {
				continue
			}
			log.Info("    --> Collecting dependent service: %s (StatefulSet)", sts.Name)
			depDir := filepath.Join(wlDir, "dependencies", sts.Name)
			_ = os.MkdirAll(depDir, 0o755)

			writeResource(filepath.Join(depDir, "statefulset.yaml"), &sts)
			describeResource(ctx, cfg, filepath.Join(depDir, "statefulset.describe.txt"), "statefulset", ns, sts.Name)
			h.collectDependentLogs(ctx, cfg, ns, sts.Name, instanceLabel, &sts.Spec.Selector.MatchLabels, depDir)
			processedWorkloads[workloadKey(KindStatefulSet, ns, sts.Name)] = true
		}
	}
}

func (h *Helm) collectDependentLogs(ctx context.Context, cfg *Config, ns, depName, instanceLabel string, matchLabels *map[string]string, depDir string) {
	client := cfg.Client.Clientset

	sel := fmt.Sprintf("app.kubernetes.io/instance=%s,app.kubernetes.io/name=%s", instanceLabel, depName)
	pods, err := client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil || len(pods.Items) == 0 {
		if matchLabels != nil {
			sel = labels.Set(*matchLabels).String()
			pods, err = client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
		}
	}

	if err != nil || pods == nil || len(pods.Items) == 0 {
		return
	}

	for i := range pods.Items {
		pod := &pods.Items[i]
		writeAggregatedLogs(ctx, cfg, ns, []corev1.Pod{*pod}, false,
			filepath.Join(depDir, "logs-"+pod.Name+".txt"))
		writeAggregatedLogs(ctx, cfg, ns, []corev1.Pod{*pod}, true,
			filepath.Join(depDir, "logs-"+pod.Name+"-previous.txt"))
	}
}

// --- Helpers ---

func newHelmActionConfig(cfg *Config, namespace string) (*action.Configuration, error) {
	actionCfg := new(action.Configuration)
	getter := newRESTClientGetter(cfg.Client.Config, namespace)
	if err := actionCfg.Init(getter, namespace, os.Getenv("HELM_DRIVER")); err != nil {
		return nil, err
	}
	return actionCfg, nil
}

func filterSecretsFromYAML(input string) string {
	decoder := yaml.NewDecoder(strings.NewReader(input))
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)

	first := true
	for {
		var node yaml.Node
		err := decoder.Decode(&node)
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Warn("Failed to decode YAML document, redacting entire content for safety")
			return ""
		}
		if isSecretDocument(&node) {
			continue
		}
		if !first {
			buf.WriteString("---\n")
		}
		if err := encoder.Encode(&node); err != nil {
			log.Warn("Failed to re-encode YAML document, redacting entire content for safety")
			return ""
		}
		first = false
	}
	_ = encoder.Close()
	return buf.String()
}

func isSecretDocument(node *yaml.Node) bool {
	if node.Kind != yaml.DocumentNode || len(node.Content) == 0 {
		return false
	}
	mapping := node.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		val := mapping.Content[i+1]
		if key.Value == "kind" && val.Value == "Secret" {
			return true
		}
	}
	return false
}

func extractWorkloadNames(manifest string) (deployNames []string, stsName string) {
	decoder := yaml.NewDecoder(strings.NewReader(manifest))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := decoder.Decode(&doc); err != nil {
			break
		}
		switch doc.Kind {
		case "Deployment":
			if doc.Metadata.Name != "" {
				deployNames = append(deployNames, doc.Metadata.Name)
			}
		case "StatefulSet":
			if stsName == "" {
				stsName = doc.Metadata.Name
			}
		}
	}
	return
}

func workloadKey(kind WorkloadKind, ns, name string) string {
	return string(kind) + "/" + ns + "/" + name
}

func deploymentHasContainer(dep *appsv1.Deployment, name string) bool {
	for _, container := range dep.Spec.Template.Spec.Containers {
		if container.Name == name {
			return true
		}
	}
	return false
}

func selectPrimaryDeployment(deployments []*appsv1.Deployment) *appsv1.Deployment {
	if len(deployments) == 0 {
		return nil
	}

	sorted := append([]*appsv1.Deployment(nil), deployments...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	for _, dep := range sorted {
		if deploymentHasContainer(dep, backstageContainer) {
			return dep
		}
	}

	return sorted[0]
}

func chartNameFromAccessor(acc release.Accessor) string {
	chartAcc, err := chart.NewAccessor(acc.Chart())
	if err != nil {
		return ""
	}
	return chartAcc.Name()
}

func chartLabel(acc release.Accessor) string {
	chartAcc, err := chart.NewAccessor(acc.Chart())
	if err != nil {
		return "unknown"
	}
	meta := chartAcc.MetadataAsMap()
	version, _ := meta["Version"].(string)
	return fmt.Sprintf("%s-%s", chartAcc.Name(), version)
}

func chartAppVersion(acc release.Accessor) string {
	chartAcc, err := chart.NewAccessor(acc.Chart())
	if err != nil {
		return ""
	}
	meta := chartAcc.MetadataAsMap()
	v, _ := meta["AppVersion"].(string)
	return v
}

func (h *Helm) writeReleasesTable(path string, releases []release.Accessor) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%-30s\t%-12s\t%-10s\t%-40s\t%-10s\t%-40s\t%s\n",
		"NAME", "NAMESPACE", "REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION")
	for _, acc := range releases {
		fmt.Fprintf(&sb, "%-30s\t%-12s\t%-10d\t%-40s\t%-10s\t%-40s\t%s\n",
			acc.Name(), acc.Namespace(), acc.Version(),
			acc.DeployedAt().Format(helmTimestampLayout),
			acc.Status(), chartLabel(acc), chartAppVersion(acc))
	}
	if len(releases) == 0 {
		sb.WriteString("No RHDH-related Helm releases found\n")
	}
	_ = os.WriteFile(path, []byte(sb.String()), 0o644)
}

func (h *Helm) writeReleasesJSON(path string, releases []release.Accessor) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	var items []map[string]any
	for _, acc := range releases {
		items = append(items, map[string]any{
			"name":        acc.Name(),
			"namespace":   acc.Namespace(),
			"revision":    fmt.Sprintf("%d", acc.Version()),
			"updated":     acc.DeployedAt().Format(time.RFC3339),
			"status":      acc.Status(),
			"chart":       chartLabel(acc),
			"app_version": chartAppVersion(acc),
		})
	}
	if items == nil {
		items = []map[string]any{}
	}
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = os.WriteFile(path, data, 0o644)
}

func releaseDescription(rel release.Releaser) string {
	if r, ok := rel.(*releasev1.Release); ok && r.Info != nil {
		return r.Info.Description
	}
	return ""
}

func (h *Helm) writeHistoryText(path string, releases []release.Releaser) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%-10s\t%-40s\t%-12s\t%-30s\t%-20s\t%s\n",
		"REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION", "DESCRIPTION")
	for _, rel := range releases {
		acc, err := release.NewAccessor(rel)
		if err != nil {
			continue
		}
		fmt.Fprintf(&sb, "%-10d\t%-40s\t%-12s\t%-30s\t%-20s\t%s\n",
			acc.Version(), acc.DeployedAt().Format(helmTimestampLayout),
			acc.Status(), chartLabel(acc), chartAppVersion(acc), releaseDescription(rel))
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(sb.String()), 0o644)
}

func (h *Helm) historyToMap(releases []release.Releaser) []map[string]any {
	var result []map[string]any
	for _, rel := range releases {
		acc, err := release.NewAccessor(rel)
		if err != nil {
			continue
		}
		result = append(result, map[string]any{
			"revision":    acc.Version(),
			"updated":     acc.DeployedAt().Format(time.RFC3339),
			"status":      acc.Status(),
			"chart":       chartLabel(acc),
			"app_version": chartAppVersion(acc),
			"description": releaseDescription(rel),
		})
	}
	return result
}

func formatReleaseStatus(acc release.Accessor, rel release.Releaser) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "NAME: %s\n", acc.Name())
	fmt.Fprintf(&sb, "LAST DEPLOYED: %s\n", acc.DeployedAt().Format("Mon Jan  2 15:04:05 2006"))
	fmt.Fprintf(&sb, "NAMESPACE: %s\n", acc.Namespace())
	fmt.Fprintf(&sb, "STATUS: %s\n", acc.Status())
	fmt.Fprintf(&sb, "REVISION: %d\n", acc.Version())
	if desc := releaseDescription(rel); desc != "" {
		fmt.Fprintf(&sb, "DESCRIPTION: %s\n", desc)
	}
	if r, ok := rel.(*releasev1.Release); ok && len(r.Info.Resources) > 0 {
		buf := new(bytes.Buffer)
		printFlags := get.NewHumanPrintFlags()
		typePrinter, _ := printFlags.ToPrinter("")
		printer := &get.TablePrinter{Delegate: typePrinter}
		var keys []string
		for key := range r.Info.Resources {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, t := range keys {
			fmt.Fprintf(buf, "==> %s\n", t)
			for _, resource := range r.Info.Resources[t] {
				if err := printer.PrintObj(resource, buf); err != nil {
					fmt.Fprintf(buf, "failed to print object type %s: %v\n", t, err)
				}
			}
			buf.WriteString("\n")
		}
		fmt.Fprintf(&sb, "RESOURCES:\n%s\n", buf.String())
	}
	if notes := acc.Notes(); notes != "" {
		fmt.Fprintf(&sb, "\nNOTES:\n%s\n", notes)
	}
	return sb.String()
}

func (h *Helm) writeStandaloneNote(path, ns, name string) {
	var sb strings.Builder
	sb.WriteString("# Standalone RHDH Helm Deployment\n")
	sb.WriteString("# ================================\n")
	sb.WriteString("# This RHDH instance was detected via workload labels/annotations rather than\n")
	sb.WriteString("# native Helm release tracking. This typically means it was deployed by rendering\n")
	sb.WriteString("# the Helm chart using 'helm template' and applying the manifests directly with\n")
	sb.WriteString("# kubectl/oc apply.\n")
	sb.WriteString("#\n")
	sb.WriteString("# As a result, Helm-specific data (values, history, hooks) is not available.\n")
	sb.WriteString("# However, we've collected the workload configuration and runtime data.\n")
	sb.WriteString("#\n")
	sb.WriteString("# Detection method: Matched labels/images indicating RHDH deployment\n")
	fmt.Fprintf(&sb, "# Namespace: %s\n", ns)
	fmt.Fprintf(&sb, "# Workload: %s\n", name)
	fmt.Fprintf(&sb, "# Collected at: %s\n\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(sb.String()), 0o644)
}

func (h *Helm) writeHelmMetadata(ctx context.Context, cfg *Config, ns, name string, kind WorkloadKind, path string) {
	client := cfg.Client.Clientset
	var workloadLabels map[string]string

	switch kind {
	case KindDeployment:
		dep, err := client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			workloadLabels = dep.Labels
		}
	case KindStatefulSet:
		sts, err := client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			workloadLabels = sts.Labels
		}
	}

	if workloadLabels == nil {
		_ = os.WriteFile(path, []byte("Could not extract metadata\n"), 0o644)
		return
	}

	getLabel := func(key string) string {
		if v, ok := workloadLabels[key]; ok {
			return v
		}
		return "N/A"
	}

	var sb strings.Builder
	sb.WriteString("# Helm Metadata\n")
	sb.WriteString("# =============\n")
	fmt.Fprintf(&sb, "Helm Chart: %s\n", getLabel("helm.sh/chart"))
	fmt.Fprintf(&sb, "App Name: %s\n", getLabel("app.kubernetes.io/name"))
	fmt.Fprintf(&sb, "App Instance: %s\n", getLabel("app.kubernetes.io/instance"))
	fmt.Fprintf(&sb, "App Version: %s\n", getLabel("app.kubernetes.io/version"))
	fmt.Fprintf(&sb, "Managed By: %s\n", getLabel("app.kubernetes.io/managed-by"))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(sb.String()), 0o644)
}

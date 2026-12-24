package collector

import (
	"regexp"

	corev1 "k8s.io/api/core/v1"
)

// What counts as "RHDH" is defined once, here. Namespace auto-detection, the
// Helm collector's workload matching, and the operator collector's resource
// filtering all consume these predicates, so they cannot drift apart: a new
// name token or image registry is added in one place and every consumer
// agrees.
var (
	rhdhNameRE  = regexp.MustCompile(`(?i)(backstage|rhdh|developer-hub)`)
	rhdhImageRE = regexp.MustCompile(`(?i)(quay\.io/rhdh|registry\.redhat\.io/rhdh|ghcr\.io/backstage/backstage)`)
	// mustGatherRE recognizes this tool's own workloads so a Helm-deployed
	// must-gather does not collect itself or count as an RHDH deployment.
	mustGatherRE = regexp.MustCompile(`(?i)must-gather`)
)

// isRHDHName reports whether a resource, chart, or release name looks like
// RHDH.
func isRHDHName(name string) bool {
	return rhdhNameRE.MatchString(name)
}

// isRHDHImage reports whether a container image is an RHDH image.
func isRHDHImage(image string) bool {
	return rhdhImageRE.MatchString(image)
}

// isMustGatherName reports whether a resource belongs to this tool itself.
func isMustGatherName(name string) bool {
	return mustGatherRE.MatchString(name)
}

// helmWorkloadLabelKeys are the workload labels whose values identify an
// RHDH workload.
var helmWorkloadLabelKeys = []string{
	"helm.sh/chart",
	"app.kubernetes.io/name",
	"app.kubernetes.io/instance",
}

// isRHDHHelmWorkload reports whether a Helm-managed workload looks like an
// RHDH instance, by label or by container image. Callers that must avoid
// collecting this tool itself additionally exclude workloads whose name
// matches isMustGatherName.
func isRHDHHelmWorkload(labels map[string]string, podSpec corev1.PodSpec) bool {
	for _, key := range helmWorkloadLabelKeys {
		if val, ok := labels[key]; ok && isRHDHName(val) {
			return true
		}
	}
	for _, c := range podSpec.Containers {
		if isRHDHImage(c.Image) {
			return true
		}
	}
	for _, c := range podSpec.InitContainers {
		if isRHDHImage(c.Image) {
			return true
		}
	}
	return false
}

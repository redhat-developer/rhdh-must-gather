package collector

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestIsRHDHName(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{"backstage prefix", "backstage-chart-1.0", true},
		{"rhdh case insensitive", "RHDH-Helm", true},
		{"developer-hub prefix", "developer-hub-app", true},
		{"rhdh operator", "rhdh-operator.v1.5.0", true},
		{"backstage operator", "backstage-operator.v1.0.0", true},
		{"backstage in name", "my-Backstage-app", true},
		{"unrelated", "postgres", false},
		{"cert manager", "cert-manager.v1.0.0", false},
		{"empty string", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isRHDHName(tt.value); got != tt.want {
				t.Errorf("isRHDHName(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestIsRHDHImage(t *testing.T) {
	tests := []struct {
		name  string
		image string
		want  bool
	}{
		{"quay rhdh image", "quay.io/rhdh/rhdh-hub-rhel9:1.5", true},
		{"registry rhdh image", "registry.redhat.io/rhdh/rhdh-hub-rhel9:latest", true},
		{"ghcr backstage image", "ghcr.io/backstage/backstage:latest", true},
		{"unrelated image", "postgres:15", false},
		{"image with rhdh in repository path only", "quay.io/someorg/rhdh-lookalike:1.0", false},
		{"empty string", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isRHDHImage(tt.image); got != tt.want {
				t.Errorf("isRHDHImage(%q) = %v, want %v", tt.image, got, tt.want)
			}
		})
	}
}

func TestIsMustGatherName(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{"must-gather", "rhdh-must-gather", true},
		{"case insensitive", "RHDH-Must-Gather", true},
		{"plain rhdh", "rhdh-hub", false},
		{"empty string", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isMustGatherName(tt.value); got != tt.want {
				t.Errorf("isMustGatherName(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestIsRHDHHelmWorkload(t *testing.T) {
	t.Run("by label", func(t *testing.T) {
		tests := []struct {
			name   string
			labels map[string]string
			want   bool
		}{
			{"helm chart label", map[string]string{"helm.sh/chart": "backstage-1.0.0"}, true},
			{"app name label", map[string]string{"app.kubernetes.io/name": "rhdh"}, true},
			{"instance label", map[string]string{"app.kubernetes.io/instance": "developer-hub"}, true},
			{"unrelated labels", map[string]string{"app": "nginx"}, false},
			{"empty labels", map[string]string{}, false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got := isRHDHHelmWorkload(tt.labels, corev1.PodSpec{})
				if got != tt.want {
					t.Errorf("isRHDHHelmWorkload(%v) = %v, want %v", tt.labels, got, tt.want)
				}
			})
		}
	})

	t.Run("by image", func(t *testing.T) {
		tests := []struct {
			name    string
			podSpec corev1.PodSpec
			want    bool
		}{
			{
				name: "quay.io rhdh image",
				podSpec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "backend", Image: "quay.io/rhdh/rhdh-hub-rhel9:latest"}},
				},
				want: true,
			},
			{
				name: "ghcr.io backstage image",
				podSpec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "postgres", Image: "postgres:15"},
						{Name: "backstage", Image: "ghcr.io/backstage/backstage:latest"},
					},
				},
				want: true,
			},
			{
				name: "rhdh init container image",
				podSpec: corev1.PodSpec{
					InitContainers: []corev1.Container{
						{Name: "init", Image: "quay.io/rhdh/rhdh-hub-rhel9:latest"},
					},
				},
				want: true,
			},
			{
				name: "unrelated image",
				podSpec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Image: "postgres:15"}},
				},
				want: false,
			},
			{
				name:    "empty pod spec",
				podSpec: corev1.PodSpec{},
				want:    false,
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got := isRHDHHelmWorkload(map[string]string{}, tt.podSpec)
				if got != tt.want {
					t.Errorf("isRHDHHelmWorkload() = %v, want %v", got, tt.want)
				}
			})
		}
	})
}

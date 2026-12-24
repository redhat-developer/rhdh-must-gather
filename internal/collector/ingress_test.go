package collector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestIngress_Name(t *testing.T) {
	i := &Ingress{}
	if got := i.Name(); got != "ingress" {
		t.Errorf("Name() = %q, want %q", got, "ingress")
	}
}

func TestIngress_Run_AllNamespaces(t *testing.T) {
	dir := t.TempDir()

	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "my-ingress", Namespace: "default"},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "example.com"}},
		},
	}

	cfg := newTestConfig(t, dir, withTypedObjs(ing))

	i := &Ingress{}
	if err := i.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-ingresses.txt"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "my-ingress") {
		t.Error("expected ingress name in output")
	}
	if !strings.Contains(content, "example.com") {
		t.Error("expected host in output")
	}
}

func TestIngress_Run_NamespaceFiltered(t *testing.T) {
	dir := t.TempDir()

	ing1 := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "ing-1", Namespace: "ns1"},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "a.example.com"}},
		},
	}
	ing2 := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "ing-2", Namespace: "ns2"},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "b.example.com"}},
		},
	}

	cfg := newTestConfig(t, dir, withTypedObjs(ing1, ing2))
	cfg.TargetNamespaces = []string{"ns1"}

	i := &Ingress{}
	if err := i.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-ingresses.txt"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "ing-1") {
		t.Error("expected ing-1 in output")
	}
	if strings.Contains(content, "ing-2") {
		t.Error("excluded namespace ns2 ingress should not appear in output")
	}
	if strings.Contains(content, "b.example.com") {
		t.Error("excluded namespace ns2 ingress host should not appear in output")
	}
}

func TestIngress_Run_NoIngresses(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir)

	i := &Ingress{}
	if err := i.Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-ingresses.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "No resources found") {
		t.Error("expected 'No resources found' for empty ingress list")
	}
}

func TestIngress_Run_NamespaceListError_RecordsFailure(t *testing.T) {
	dir := t.TempDir()

	cfg := newTestConfig(t, dir)
	cfg.TargetNamespaces = []string{"ns1"}
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("list", "ingresses",
		func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("ingress list denied")
		})

	i := &Ingress{}
	// A per-namespace list failure must not abort the collector: partial
	// artifacts are still written and the failure is recorded for the
	// gather loop instead of being returned.
	if err := i.Run(context.Background(), cfg); err != nil {
		t.Fatalf("Run should not fail hard on a namespace list error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "all-ingresses.txt")); err != nil {
		t.Error("expected partial output despite list failure")
	}

	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list ingresses in namespace ns1") {
		t.Errorf("recorded failure = %q, want it to mention the namespace", recorded[0].Error())
	}
}

func TestIngressClass(t *testing.T) {
	className := "nginx"
	tests := []struct {
		name string
		ing  *networkingv1.Ingress
		want string
	}{
		{
			name: "spec field",
			ing: &networkingv1.Ingress{
				Spec: networkingv1.IngressSpec{IngressClassName: &className},
			},
			want: "nginx",
		},
		{
			name: "no class",
			ing:  &networkingv1.Ingress{},
			want: "<none>",
		},
		{
			name: "annotation fallback",
			ing: func() *networkingv1.Ingress {
				ing := &networkingv1.Ingress{}
				ing.Annotations = map[string]string{"kubernetes.io/ingress.class": "haproxy"}
				return ing
			}(),
			want: "haproxy",
		},
		{
			name: "spec takes precedence over annotation",
			ing: func() *networkingv1.Ingress {
				ing := &networkingv1.Ingress{
					Spec: networkingv1.IngressSpec{IngressClassName: &className},
				}
				ing.Annotations = map[string]string{"kubernetes.io/ingress.class": "haproxy"}
				return ing
			}(),
			want: "nginx",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ingressClass(tt.ing)
			if got != tt.want {
				t.Errorf("ingressClass() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIngressPorts(t *testing.T) {
	defaultBackend := &networkingv1.IngressBackend{
		Service: &networkingv1.IngressServiceBackend{Name: "svc", Port: networkingv1.ServiceBackendPort{Number: 8080}},
	}
	tests := []struct {
		name           string
		rules          []networkingv1.IngressRule
		tls            []networkingv1.IngressTLS
		defaultBackend *networkingv1.IngressBackend
		want           string
	}{
		{
			name:  "rules only",
			rules: []networkingv1.IngressRule{{Host: "example.com"}},
			want:  "80",
		},
		{
			name:           "tls and default backend",
			tls:            []networkingv1.IngressTLS{{Hosts: []string{"example.com"}}},
			defaultBackend: defaultBackend,
			want:           "80, 443",
		},
		{
			name:  "rules and tls",
			rules: []networkingv1.IngressRule{{Host: "example.com"}},
			tls:   []networkingv1.IngressTLS{{Hosts: []string{"example.com"}}},
			want:  "80, 443",
		},
		{
			name:           "default backend only",
			defaultBackend: defaultBackend,
			want:           "80",
		},
		{
			name: "tls only no backend",
			tls:  []networkingv1.IngressTLS{{Hosts: []string{"example.com"}}},
			want: "443",
		},
		{
			name: "neither",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ingressPorts(tt.rules, tt.tls, tt.defaultBackend)
			if got != tt.want {
				t.Errorf("ingressPorts() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIngressHosts(t *testing.T) {
	tests := []struct {
		name  string
		rules []networkingv1.IngressRule
		want  string
	}{
		{
			name: "multiple hosts",
			rules: []networkingv1.IngressRule{
				{Host: "a.example.com"},
				{Host: "b.example.com"},
			},
			want: "a.example.com,b.example.com",
		},
		{
			name: "no hosts",
			want: "*",
		},
		{
			name:  "empty host string",
			rules: []networkingv1.IngressRule{{}},
			want:  "*",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ingressHosts(tt.rules)
			if got != tt.want {
				t.Errorf("ingressHosts() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIngressAddress(t *testing.T) {
	tests := []struct {
		name      string
		lbIngress []networkingv1.IngressLoadBalancerIngress
		want      string
	}{
		{
			name:      "ip",
			lbIngress: []networkingv1.IngressLoadBalancerIngress{{IP: "10.0.0.1"}},
			want:      "10.0.0.1",
		},
		{
			name:      "hostname",
			lbIngress: []networkingv1.IngressLoadBalancerIngress{{Hostname: "lb.example.com"}},
			want:      "lb.example.com",
		},
		{
			name: "empty",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ingressAddress(tt.lbIngress)
			if got != tt.want {
				t.Errorf("ingressAddress() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestIngress_Run_ListError pins the cluster-wide failure path: the error is
// recorded in the output directory, recorded on the config for the gather
// loop, and the collector does not fail the run.
func TestIngress_Run_ListError(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir)
	cfg.Client.Clientset.(*fakeclientset.Clientset).PrependReactor("list", "ingresses",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("ingresses down")
		})

	if err := (&Ingress{}).Run(context.Background(), cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "all-ingresses.txt"))
	if err != nil {
		t.Fatalf("expected all-ingresses.txt with the collect error: %v", err)
	}
	if !strings.Contains(string(data), "list ingresses") {
		t.Errorf("all-ingresses.txt = %q, want it to record the listing failure", data)
	}

	recorded := cfg.DrainFailures()
	if len(recorded) != 1 {
		t.Fatalf("expected 1 recorded failure, got %d", len(recorded))
	}
	if !strings.Contains(recorded[0].Error(), "list ingresses") {
		t.Errorf("recorded failure = %q, want it to mention 'list ingresses'", recorded[0].Error())
	}
}

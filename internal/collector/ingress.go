package collector

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

var _ Collector = (*Ingress)(nil)

type Ingress struct{}

func (i *Ingress) Name() string { return "ingress" }

func (i *Ingress) Run(ctx context.Context, cfg *Config) error {
	log.Info("Starting Ingress data collection...")

	outPath := filepath.Join(cfg.BasePath, "all-ingresses.txt")

	ingresses, err := listScoped(ctx, cfg, "ingresses", func(ctx context.Context, ns string) ([]networkingv1.Ingress, error) {
		list, err := cfg.Client.Clientset.NetworkingV1().Ingresses(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	})
	if err != nil {
		cfg.writeCollectError(outPath, "list ingresses", err)
		return nil
	}

	rows := make([][]string, len(ingresses))
	for i := range ingresses {
		ing := &ingresses[i]
		rows[i] = []string{
			ing.Namespace,
			ing.Name,
			ingressClass(ing),
			ingressHosts(ing.Spec.Rules),
			ingressAddress(ing.Status.LoadBalancer.Ingress),
			ingressPorts(ing.Spec.Rules, ing.Spec.TLS, ing.Spec.DefaultBackend),
			duration.ShortHumanDuration(time.Since(ing.CreationTimestamp.Time)),
		}
	}
	return writeSimpleTable(outPath,
		[]int{15, 45, 15, 50, 50, 10},
		[]string{"NAMESPACE", "NAME", "CLASS", "HOSTS", "ADDRESS", "PORTS", "AGE"},
		rows, "No resources found\n")
}

func ingressHosts(rules []networkingv1.IngressRule) string {
	var hosts []string
	for _, r := range rules {
		if r.Host != "" {
			hosts = append(hosts, r.Host)
		}
	}
	if len(hosts) == 0 {
		return "*"
	}
	return strings.Join(hosts, ",")
}

func ingressAddress(lbIngress []networkingv1.IngressLoadBalancerIngress) string {
	var addrs []string
	for _, lb := range lbIngress {
		if lb.IP != "" {
			addrs = append(addrs, lb.IP)
		} else if lb.Hostname != "" {
			addrs = append(addrs, lb.Hostname)
		}
	}
	return strings.Join(addrs, ",")
}

func ingressClass(ing *networkingv1.Ingress) string {
	if ing.Spec.IngressClassName != nil {
		return *ing.Spec.IngressClassName
	}
	if v, ok := ing.Annotations["kubernetes.io/ingress.class"]; ok {
		return v
	}
	return "<none>"
}

func ingressPorts(rules []networkingv1.IngressRule, tls []networkingv1.IngressTLS, defaultBackend *networkingv1.IngressBackend) string {
	var ports []string
	if len(rules) > 0 || defaultBackend != nil {
		ports = append(ports, "80")
	}
	if len(tls) > 0 {
		ports = append(ports, "443")
	}
	if len(ports) == 0 {
		return ""
	}
	return strings.Join(ports, ", ")
}


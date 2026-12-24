package collector

import (
	"context"
	"os"
	"path/filepath"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/redhat-developer/rhdh-must-gather/internal/log"
)

var _ Collector = (*Route)(nil)

type Route struct{}

func (r *Route) Name() string { return "route" }

var routeGVR = schema.GroupVersionResource{
	Group:    "route.openshift.io",
	Version:  "v1",
	Resource: "routes",
}

func (r *Route) Run(ctx context.Context, cfg *Config) error {
	log.Info("Starting OCP Route data collection...")

	outPath := filepath.Join(cfg.BasePath, "all-routes.txt")

	hasRoutes, err := cfg.Client.HasAPIGroup("route.openshift.io")
	if err != nil {
		cfg.writeCollectError(outPath, "check route API group", err)
		return nil
	}
	if !hasRoutes {
		log.Info("Route API not available (not an OpenShift cluster)")
		return os.WriteFile(outPath, []byte("Route API not available (not an OpenShift cluster)\n"), 0o644)
	}

	items, err := listDynamic(ctx, cfg, routeGVR)
	if err != nil {
		cfg.writeCollectError(outPath, "list routes", err)
		return nil
	}

	rows := make([][]string, len(items))
	for i, item := range items {
		rows[i] = []string{
			getString(item, "metadata", "namespace"),
			getString(item, "metadata", "name"),
			getString(item, "spec", "host"),
		}
	}
	// A width for every column keeps the original byte format, which padded
	// HOST to 50 characters.
	return writeSimpleTable(outPath, []int{30, 40, 50}, []string{"NAMESPACE", "NAME", "HOST"}, rows, "No resources found\n")
}

func getString(obj unstructured.Unstructured, fields ...string) string {
	val, _, _ := nestedString(obj.Object, fields...)
	return val
}


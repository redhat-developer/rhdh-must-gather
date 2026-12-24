package collector

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v4/pkg/action"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"

	"github.com/spf13/cobra"
	kcmdutil "k8s.io/kubectl/pkg/cmd/util"
)

func TestNamespaceInspectName(t *testing.T) {
	n := &NamespaceInspect{}
	if got := n.Name(); got != "namespace-inspect" {
		t.Errorf("Name() = %q, want namespace-inspect", got)
	}
}

func TestRemoveSecrets(t *testing.T) {
	t.Run("removes secrets dir and files", func(t *testing.T) {
		dir := t.TempDir()
		secretsDir := filepath.Join(dir, "ns1", "secrets")
		_ = os.MkdirAll(secretsDir, 0o755)
		_ = os.WriteFile(filepath.Join(secretsDir, "db-creds.yaml"), []byte("secret data"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "ns1", "secrets.yaml"), []byte("secret list"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "ns1", "configmaps.yaml"), []byte("config data"), 0o644)

		n := &NamespaceInspect{}
		cfg := &Config{WithSecrets: false}
		n.removeSecrets(cfg, dir)

		if _, err := os.Stat(secretsDir); !os.IsNotExist(err) {
			t.Error("expected secrets dir to be removed")
		}
		if _, err := os.Stat(filepath.Join(dir, "ns1", "secrets.yaml")); !os.IsNotExist(err) {
			t.Error("expected secrets.yaml to be removed")
		}
		if _, err := os.Stat(filepath.Join(dir, "ns1", "configmaps.yaml")); err != nil {
			t.Error("expected configmaps.yaml to be preserved")
		}
	})

	t.Run("skips when withSecrets is true", func(t *testing.T) {
		dir := t.TempDir()
		secretsDir := filepath.Join(dir, "secrets")
		_ = os.MkdirAll(secretsDir, 0o755)
		_ = os.WriteFile(filepath.Join(secretsDir, "data.yaml"), []byte("secret"), 0o644)

		n := &NamespaceInspect{}
		cfg := &Config{WithSecrets: true}
		n.removeSecrets(cfg, dir)

		if _, err := os.Stat(secretsDir); err != nil {
			t.Error("expected secrets dir to remain when withSecrets=true")
		}
	})
}

func TestWriteSummary(t *testing.T) {
	dir := t.TempDir()
	n := &NamespaceInspect{}
	cfg := &Config{Since: 5 * time.Minute}
	n.writeSummary(cfg, dir, []string{"ns1", "ns2"})

	data, err := os.ReadFile(filepath.Join(dir, "inspection-summary.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "Number of namespaces inspected: 2") {
		t.Error("expected namespace count")
	}
	if !strings.Contains(content, "ns1") || !strings.Contains(content, "ns2") {
		t.Error("expected namespace names")
	}
	if !strings.Contains(content, "Secrets (excluded") {
		t.Error("expected secrets excluded note")
	}
}

func TestWriteSummary_WithSecrets(t *testing.T) {
	dir := t.TempDir()
	n := &NamespaceInspect{}
	cfg := &Config{WithSecrets: true, SinceTime: "2024-01-01T00:00:00Z"}
	n.writeSummary(cfg, dir, []string{"ns1"})

	data, err := os.ReadFile(filepath.Join(dir, "inspection-summary.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "Secrets (included") {
		t.Error("expected secrets included note")
	}
	if !strings.Contains(content, "since-time: 2024-01-01T00:00:00Z") {
		t.Error("expected since-time value")
	}
}

func TestNamespaceInspect_Run_NoNamespaces(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(t, dir)
	// Provide Helm config factory to avoid REST config errors
	emptyStore := storage.Init(driver.NewMemory())
	cfg.HelmConfigFactory = func(_ string) (*action.Configuration, error) {
		return &action.Configuration{Releases: emptyStore, KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, nil
	}

	n := &NamespaceInspect{}
	err := n.Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	outDir := filepath.Join(dir, "namespace-inspect")
	noNSFile := filepath.Join(outDir, "no-namespaces.txt")
	data, err := os.ReadFile(noNSFile)
	if err != nil {
		t.Fatalf("expected no-namespaces.txt: %v", err)
	}
	if !strings.Contains(string(data), "No namespaces detected") {
		t.Error("expected 'No namespaces detected' message")
	}
}

func TestRedirectKlog(t *testing.T) {
	dir := t.TempDir()
	_, cleanup := redirectKlog(dir)
	defer cleanup()

	logPath := filepath.Join(dir, "inspect.log")
	if _, err := os.Stat(logPath); err != nil {
		t.Error("expected inspect.log to be created")
	}
}

func TestRunInspectCmd_Success(t *testing.T) {
	cmd := &cobra.Command{
		Use: "test",
		RunE: func(cmd *cobra.Command, args []string) error {
			return nil
		},
	}
	if err := runInspectCmd(cmd); err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
}

func TestRunInspectCmd_FatalRecovery(t *testing.T) {
	cmd := &cobra.Command{
		Use: "test",
		RunE: func(cmd *cobra.Command, args []string) error {
			kcmdutil.CheckErr(fmt.Errorf("simulated fatal"))
			return nil
		},
	}
	err := runInspectCmd(cmd)
	if err == nil {
		t.Fatal("expected error from fatal recovery")
	}
	if !strings.Contains(err.Error(), "simulated fatal") {
		t.Errorf("error = %q, expected to contain 'simulated fatal'", err.Error())
	}
}

func TestInspectFatalError(t *testing.T) {
	e := inspectFatalError("test error message")
	if e.Error() != "test error message" {
		t.Errorf("Error() = %q, want 'test error message'", e.Error())
	}
}

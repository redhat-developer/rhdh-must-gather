package cli

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/redhat-developer/rhdh-must-gather/internal/collector"
)

func TestBuildScriptList_Default(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{})
	if err := cmd.ParseFlags([]string{}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	scripts := buildScriptList(cmd)

	expected := []string{"platform", "helm", "operator", "orchestrator", "route", "ingress", "namespace-inspect", "network-policies"}
	if len(scripts) != len(expected) {
		t.Fatalf("got %d scripts, want %d: %v", len(scripts), len(expected), scripts)
	}
	for i, s := range expected {
		if scripts[i] != s {
			t.Errorf("scripts[%d] = %q, want %q", i, scripts[i], s)
		}
	}
}

func TestBuildScriptList_WithClusterInfo(t *testing.T) {
	cmd := newRootCmd()
	if err := cmd.ParseFlags([]string{"--with-cluster-info"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	scripts := buildScriptList(cmd)

	expected := []string{"platform", "helm", "operator", "orchestrator", "route", "ingress", "namespace-inspect", "network-policies", "cluster-info"}
	if !slices.Equal(scripts, expected) {
		t.Errorf("got %v, want %v", scripts, expected)
	}
}

func TestBuildScriptList_DeprecatedClusterInfoAlias(t *testing.T) {
	cmd := newRootCmd()
	if err := cmd.ParseFlags([]string{"--cluster-info"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	scripts := buildScriptList(cmd)

	found := false
	for _, s := range scripts {
		if s == "cluster-info" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("deprecated --cluster-info alias should still enable cluster-info collector, got %v", scripts)
	}
}

// TestBuildScriptList_AliasPrecedence pins how a deprecated alias interacts
// with an explicitly passed replacement flag: the replacement is authoritative
// once the user sets it, so --with-cluster-info=false disables the collector
// even when the deprecated alias is passed alongside.
func TestBuildScriptList_AliasPrecedence(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		enabled bool
	}{
		{name: "alias alone still enables", args: []string{"--cluster-info"}, enabled: true},
		{name: "alias plus explicit replacement", args: []string{"--cluster-info", "--with-cluster-info"}, enabled: true},
		{name: "explicit replacement false wins over alias", args: []string{"--cluster-info", "--with-cluster-info=false"}, enabled: false},
		{name: "replacement alone", args: []string{"--with-cluster-info"}, enabled: true},
		{name: "replacement false alone", args: []string{"--with-cluster-info=false"}, enabled: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRootCmd()
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}

			scripts := buildScriptList(cmd)

			if got := slices.Contains(scripts, "cluster-info"); got != tc.enabled {
				t.Errorf("cluster-info enabled = %v, want %v (args: %v)", got, tc.enabled, tc.args)
			}
		})
	}
}

func TestBuildScriptList_WithExclusions(t *testing.T) {
	cmd := newRootCmd()
	if err := cmd.ParseFlags([]string{"--without-helm", "--without-operator"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	scripts := buildScriptList(cmd)

	for _, s := range scripts {
		if s == "helm" || s == "operator" {
			t.Errorf("excluded script %q still in list", s)
		}
	}
	// Every Default collector except the two excluded, plus every AlwaysOn one.
	want := countMode(collector.Default) - 2 + countMode(collector.AlwaysOn)
	if len(scripts) != want {
		t.Errorf("got %d scripts, want %d: %v", len(scripts), want, scripts)
	}
}

func TestBuildScriptList_ExcludeAll(t *testing.T) {
	cmd := newRootCmd()
	var args []string
	for _, r := range collector.All() {
		if r.RunMode == collector.Default {
			args = append(args, "--without-"+r.Name)
		}
	}
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	scripts := buildScriptList(cmd)

	// Excluding every Default collector leaves exactly the AlwaysOn ones
	// (network-policies today). Derived from the registry so adding a second
	// AlwaysOn collector updates this test instead of breaking it.
	want := make([]string, 0, 1)
	for _, r := range collector.All() {
		if r.RunMode == collector.AlwaysOn {
			want = append(want, r.Name)
		}
	}
	if !slices.Equal(scripts, want) {
		t.Errorf("got %v, want %v", scripts, want)
	}
}

// TestCollectorFlagsByMode locks the registry-driven flag contract: the run mode
// alone decides which flags exist, and deprecated aliases stay hidden.
func TestCollectorFlagsByMode(t *testing.T) {
	flags := newRootCmd().Flags()

	for _, r := range collector.All() {
		t.Run(r.Name, func(t *testing.T) {
			withFlag := flags.Lookup("with-" + r.Name)
			withoutFlag := flags.Lookup("without-" + r.Name)

			switch r.RunMode {
			case collector.Default:
				if withoutFlag == nil {
					t.Errorf("Default collector %q should have --without-%s", r.Name, r.Name)
				}
				if withFlag != nil {
					t.Errorf("Default collector %q should not have --with-%s", r.Name, r.Name)
				}
			case collector.AlwaysOn:
				if withFlag != nil || withoutFlag != nil {
					t.Errorf("AlwaysOn collector %q should have no flag", r.Name)
				}
			case collector.OptIn:
				if withFlag == nil {
					t.Errorf("OptIn collector %q should have --with-%s", r.Name, r.Name)
				}
				if withoutFlag != nil {
					t.Errorf("OptIn collector %q should not have --without-%s", r.Name, r.Name)
				}
			}

			for _, alias := range r.FlagAliases {
				f := flags.Lookup(alias)
				if f == nil {
					t.Errorf("deprecated alias --%s for %q is not registered", alias, r.Name)
					continue
				}
				if !f.Hidden {
					t.Errorf("deprecated alias --%s should be hidden from help", alias)
				}
			}
		})
	}
}

// countMode returns how many registered collectors use the given run mode.
func countMode(mode collector.RunMode) int {
	n := 0
	for _, r := range collector.All() {
		if r.RunMode == mode {
			n++
		}
	}
	return n
}

func TestWarnDeprecatedCollectorFlags(t *testing.T) {
	const wantWarn = "--cluster-info is deprecated, use --with-cluster-info instead"

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "deprecated alias", args: []string{"--cluster-info"}, want: wantWarn},
		{
			name: "alias and replacement together still warns",
			args: []string{"--cluster-info", "--with-cluster-info"},
			want: wantWarn,
		},
		{name: "replacement only", args: []string{"--with-cluster-info"}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRootCmd()
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}

			oldStderr := os.Stderr
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			os.Stderr = w

			warnDeprecatedCollectorFlags(cmd)

			if err := w.Close(); err != nil {
				t.Fatalf("closing stderr pipe: %v", err)
			}
			os.Stderr = oldStderr

			out, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("reading stderr: %v", err)
			}
			got := string(out)

			switch {
			case tc.want == "" && strings.Contains(got, "deprecated"):
				t.Errorf("unexpected deprecation warning: %q", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Errorf("stderr = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestHeapDumpMethodValidation(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		wantErr bool
	}{
		{"inspector", "inspector", false},
		{"sigusr2", "sigusr2", false},
		{"invalid", "invalid", true},
		{"empty", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newRootCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs([]string{"--heap-dump-method", tt.method})
			err := cmd.Execute()
			if (err != nil) != tt.wantErr {
				t.Errorf("method=%q: got err=%v, wantErr=%v", tt.method, err, tt.wantErr)
			}
		})
	}
}

func TestPreRunE_SinceValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "both since and since-time",
			args:    []string{"--since", "5m", "--since-time", "2024-01-01T00:00:00Z"},
			wantErr: "at most one of --since or --since-time",
		},
		{
			name:    "invalid since duration",
			args:    []string{"--since", "not-a-duration"},
			wantErr: "--since must be a valid Go duration",
		},
		{
			name:    "negative since",
			args:    []string{"--since", "-1h"},
			wantErr: "--since must be a positive duration",
		},
		{
			name:    "sub-second since",
			args:    []string{"--since", "500ms"},
			wantErr: "--since must be at least 1s",
		},
		{
			name:    "invalid since-time",
			args:    []string{"--since-time", "not-a-timestamp"},
			wantErr: "--since-time must be a valid RFC3339 timestamp",
		},
		{
			name: "valid since",
			args: []string{"--since", "5m"},
		},
		{
			name: "valid since-time",
			args: []string{"--since-time", "2024-01-01T00:00:00Z"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newRootCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %q, want to contain %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestGetVersion_EnvOverride(t *testing.T) {
	t.Setenv("RHDH_MUST_GATHER_VERSION", "1.2.3-test")
	v := getVersion()
	if v != "1.2.3-test" {
		t.Errorf("getVersion() = %q, want %q", v, "1.2.3-test")
	}
}

func TestGetVersion_Compiled(t *testing.T) {
	t.Setenv("RHDH_MUST_GATHER_VERSION", "")
	v := getVersion()
	if v != version {
		t.Errorf("getVersion() = %q, want compiled-in %q", v, version)
	}
}

func TestUnknownFlagsAllowed(t *testing.T) {
	cmd := newRootCmd()
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
	cmd.SetArgs([]string{"--some-unknown-flag"})
	err := cmd.Execute()
	if err != nil {
		t.Errorf("unknown flag should be allowed, got: %v", err)
	}
}

func TestObfuscateSubcommandCleansTree(t *testing.T) {
	input := t.TempDir()
	output := t.TempDir()
	report := t.TempDir()
	if err := os.WriteFile(filepath.Join(input, "kubelet.log"), []byte("node 10.9.8.7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte(obfuscateConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	args := obfuscateCommandArgs(config, input, output, report, 2)
	cmd := newRootCmd()
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute obfuscate: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(output, "kubelet.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "10.9.8.7") {
		t.Fatalf("IP was not obfuscated: %s", body)
	}
	if _, err := os.Stat(filepath.Join(output, "report.yaml")); !os.IsNotExist(err) {
		t.Fatalf("report.yaml published in output: %v", err)
	}
	if _, err := os.Stat(filepath.Join(report, "report.yaml")); err != nil {
		t.Fatalf("report.yaml missing from report dir: %v", err)
	}
}

func TestObfuscateWorkers(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		want    int
		wantErr bool
	}{
		{"default", "", defaultObfuscateWorkers(), false},
		{"override", "4", 4, false},
		{"one", "1", 1, false},
		{"zero skips obfuscation", "0", 0, false},
		{"all uses GOMAXPROCS", "all", runtime.GOMAXPROCS(0), false},
		{"ALL uses GOMAXPROCS", "ALL", runtime.GOMAXPROCS(0), false},
		{"invalid string", "abc", 0, true},
		{"negative", "-1", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(envObfuscateWorkers, tt.env)
			got, err := obfuscateWorkers()
			if (err != nil) != tt.wantErr {
				t.Fatalf("obfuscateWorkers() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("obfuscateWorkers() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestParseCPUMax(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{"4 CPUs", "400000 100000", 4},
		{"1.5 CPUs rounds up to 2", "150000 100000", 2},
		{"0.5 CPUs rounds up to 1", "50000 100000", 1},
		{"unlimited", "max 100000", 0},
		{"empty", "", 0},
		{"garbage", "not a number", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseCPUMax(tt.input); got != tt.want {
				t.Errorf("parseCPUMax(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestParseCPUQuotaPeriod(t *testing.T) {
	tests := []struct {
		name   string
		quota  string
		period string
		want   int
	}{
		{"4 CPUs", "400000", "100000", 4},
		{"1.5 CPUs rounds up to 2", "150000", "100000", 2},
		{"0.5 CPUs rounds up to 1", "50000", "100000", 1},
		{"no limit", "-1", "100000", 0},
		{"invalid quota", "abc", "100000", 0},
		{"invalid period", "400000", "abc", 0},
		{"zero period", "400000", "0", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseCPUQuotaPeriod(tt.quota, tt.period); got != tt.want {
				t.Errorf("parseCPUQuotaPeriod(%q, %q) = %d, want %d", tt.quota, tt.period, got, tt.want)
			}
		})
	}
}

const obfuscateConfig = `config:
  obfuscate:
    - type: IP
      replacementType: Consistent
      target: All
    - type: MAC
      replacementType: Consistent
      target: All
`

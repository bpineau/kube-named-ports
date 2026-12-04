package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigurationPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("cluster: file\nzone: us-central1\nresync-interval: 17\nlog:\n  level: info\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KMP_CLUSTER", "environment")
	t.Setenv("KMP_LOG_DOT_LEVEL", "warning")
	var got options
	command := newCommand(func(_ context.Context, o options) error { got = o; return nil })
	command.SetArgs([]string{"-c", path, "--cluster=flag", "--dry-run"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if got.Cluster != "flag" || got.Location != "us-central1" || got.Log.Level != "warning" || !got.DryRun || got.ResyncInterval != 17 {
		t.Errorf("options = %+v", got)
	}
}

func TestCommandRejectsInvalidConfig(t *testing.T) {
	for _, args := range [][]string{{"--config", filepath.Join(t.TempDir(), "missing")}, {"--cluster=x", "--resync-interval=-1"}, {"--cluster=x", "--healthcheck-port=65536"}, {"--cluster=x", "--location=a", "--zone=b"}, {"unexpected"}} {
		cmd := newCommand(func(context.Context, options) error { t.Fatal("started manager with invalid settings"); return nil })
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	cmd := newCommand(nil)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version", "--log-level=debug"})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), version) {
		t.Fatalf("version = %q, err=%v", out.String(), err)
	}
}

func TestKubeconfigEnvironmentOverridesYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("cluster: example\nkube-config: from-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, standardEnv, appEnv, flag, explicitPath string
	}{
		{name: "YAML", explicitPath: "from-file"},
		{name: "client-go loads and merges KUBECONFIG", standardEnv: "one:two"},
		{name: "prefixed environment", standardEnv: "one:two", appEnv: "from-env", explicitPath: "from-env"},
		{name: "flag overrides environment", standardEnv: "one:two", appEnv: "from-env", flag: "from-flag", explicitPath: "from-flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KUBECONFIG", tc.standardEnv)
			t.Setenv("KMP_KUBE_CONFIG", tc.appEnv)
			cmd := newCommand(func(_ context.Context, o options) error {
				if o.Kubeconfig != tc.explicitPath {
					t.Errorf("explicit kubeconfig %q, want %q", o.Kubeconfig, tc.explicitPath)
				}
				return nil
			})
			args := []string{"--config", path}
			if tc.flag != "" {
				args = append(args, "--kube-config", tc.flag)
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLocalBinaryIsNotLoadedAsConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	if err := os.WriteFile(appName, []byte{0xfe, 0xed, 0xfa, 0xcf}, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := newCommand(func(context.Context, options) error { return nil })
	cmd.SetArgs([]string{"--cluster=example"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

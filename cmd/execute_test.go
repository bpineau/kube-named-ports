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
		cmd := newCommand(func(context.Context, options) error { t.Fatal("started the manager with invalid settings"); return nil })
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Errorf("command accepted invalid arguments %v", args)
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

func TestLocationAliasUsesHighestPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, fileKey, envLocation, envZone string
		flags                               []string
		want                                string
		wantErr                             bool
	}{
		{name: "flag replaces legacy file key", fileKey: "zone", flags: []string{"--location=new"}, want: "new"},
		{name: "legacy flag replaces environment", envLocation: "old", flags: []string{"--zone=new"}, want: "new"},
		{name: "environment replaces canonical file key", fileKey: "location", envZone: "new", want: "new"},
		{name: "explicit empty flag enables discovery", fileKey: "zone", flags: []string{"--location="}},
		{name: "conflicting environment values", envLocation: "one", envZone: "two", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KMP_LOCATION", tc.envLocation)
			t.Setenv("KMP_ZONE", tc.envZone)
			config := "cluster: example\n"
			if tc.fileKey != "" {
				config += tc.fileKey + ": old\n"
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := newCommand(func(_ context.Context, o options) error {
				if tc.wantErr || o.Location != tc.want {
					t.Errorf("started with location %q, want %q", o.Location, tc.want)
				}
				return nil
			})
			cmd.SetArgs(append([]string{"--config", path}, tc.flags...))
			if err := cmd.Execute(); (err != nil) != tc.wantErr {
				t.Fatalf("command returned %v", err)
			}
		})
	}
}

func TestRejectLossyConfigurationValues(t *testing.T) {
	for _, setting := range []string{`dry-run: ""`, "dry-run:", "dry-run: 0.3", "leader-elect: 2", "resync-interval: 0.5", "healthcheck-port: true"} {
		t.Run(setting, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("cluster: example\n"+setting+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := newCommand(func(_ context.Context, o options) error {
				t.Fatalf("accepted %s (dry run %t, interval %d)", setting, o.DryRun, o.ResyncInterval)
				return nil
			})
			cmd.SetArgs([]string{"--config", path})
			if err := cmd.Execute(); err == nil {
				t.Fatal("command accepted an invalid configuration")
			}
		})
	}
}

func TestOverriddenConfigValuesDoNotPreventStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("cluster: example\ndry-run:\nresync-interval: 0.5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KMP_RESYNC_INTERVAL", "60")
	cmd := newCommand(func(_ context.Context, o options) error {
		if !o.DryRun || o.ResyncInterval != 60 {
			t.Errorf("dry run %t, interval %d", o.DryRun, o.ResyncInterval)
		}
		return nil
	})
	cmd.SetArgs([]string{"--config", path, "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestWatchNamespaceScope(t *testing.T) {
	for _, tc := range []struct {
		name, yaml  string
		env         *string
		flags, want []string
		reject      bool
	}{
		{name: "default"},
		{name: "list in YAML", yaml: "[blue, green]", want: []string{"blue", "green"}},
		{name: "environment overrides file", yaml: "[blue]", env: new("green,tools"), want: []string{"green", "tools"}},
		{name: "repeated flag overrides environment", env: new("green"), flags: []string{"--watch-namespaces=blue", "--watch-namespaces=tools"}, want: []string{"blue", "tools"}},
		{name: "empty flag", flags: []string{"--watch-namespaces="}, reject: true},
		{name: "empty environment", yaml: "[blue]", env: new(""), reject: true},
		{name: "empty list", yaml: "[]", reject: true},
		{name: "null", yaml: "null", reject: true},
		{name: "wildcard", yaml: "['*']", reject: true},
		{name: "non-string name", yaml: "[123]", reject: true},
		{name: "empty member", env: new("blue,,green"), reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "cluster: example\n"
			if tc.yaml != "" {
				body += "watch-namespaces: " + tc.yaml + "\n"
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.env != nil {
				t.Setenv("KMP_WATCH_NAMESPACES", *tc.env)
			}
			cmd := newCommand(func(_ context.Context, o options) error {
				scope := o.managerOptions().Cache.DefaultNamespaces
				if len(scope) != len(tc.want) {
					t.Fatalf("unexpected cache scope %v", scope)
				}
				for _, ns := range tc.want {
					if _, ok := scope[ns]; !ok {
						t.Errorf("namespace %q is missing from cache scope", ns)
					}
				}
				return nil
			})
			cmd.SetArgs(append([]string{"--config", path}, tc.flags...))
			if err := cmd.Execute(); (err != nil) != tc.reject {
				t.Fatalf("got error %v, reject = %t", err, tc.reject)
			}
		})
	}
}

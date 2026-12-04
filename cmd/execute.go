// Package cmd configures and runs the kube-named-ports controller.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

const appName = "kube-named-ports"

var version = "dev"

type options struct {
	Cluster         string
	Project         string
	Location        string
	Zone            string
	APIServer       string `mapstructure:"api-server"`
	Kubeconfig      string `mapstructure:"kube-config"`
	DryRun          bool   `mapstructure:"dry-run"`
	HealthPort      int    `mapstructure:"healthcheck-port"`
	ResyncInterval  int    `mapstructure:"resync-interval"`
	LeaderElect     bool   `mapstructure:"leader-elect"`
	LeaderNamespace string `mapstructure:"leader-election-namespace"`
	MetricsAddress  string `mapstructure:"metrics-bind-address"`
	Log             logOptions
}

// Execute runs the CLI until the controller stops or ctx is canceled.
func Execute(ctx context.Context) error { return newCommand(run).ExecuteContext(ctx) }

func newCommand(start func(context.Context, options) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:           appName,
		Short:         "Reconcile GKE instance group named ports from Service annotations",
		Args:          cobra.NoArgs,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o, err := readOptions(cmd.Flags())
			if err != nil {
				return err
			}
			return start(cmd.Context(), o)
		},
	}
	f := cmd.PersistentFlags()
	f.StringP("config", "c", "", "YAML configuration file")
	f.StringP("cluster", "n", "", "GKE cluster name (required)")
	f.StringP("project", "j", "", "Google Cloud project (defaults to instance metadata)")
	f.String("location", "", "GKE control plane region or zone (defaults to discovery)")
	f.StringP("zone", "z", "", "Alias for --location")
	f.StringP("api-server", "s", "", "Kubernetes API server URL override")
	f.StringP("kube-config", "k", "", "Kubeconfig file (defaults to standard Kubernetes client discovery)")
	f.BoolP("dry-run", "d", false, "Log proposed named ports without writing to Compute")
	f.IntP("healthcheck-port", "p", 0, "HTTP port for /health and /readyz (0 disables probes)")
	f.IntP("resync-interval", "i", 900, "Seconds between cloud drift checks (0 disables periodic checks)")
	f.Bool("leader-elect", false, "Coordinate replicas using a Kubernetes Lease")
	f.String("leader-election-namespace", "", "Lease namespace (defaults to the Pod namespace)")
	f.String("metrics-bind-address", "0", "HTTP address for Prometheus metrics (0 disables metrics)")
	f.StringP("log-level", "v", "debug", "Log level (trace, debug, info, warning, error, fatal, panic)")
	f.StringP("log-output", "o", "stderr", "Log destination (stderr, stdout, syslog)")
	f.StringP("log-server", "r", "", "UDP syslog host:port for --log-output=syslog")
	cmd.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s version %s\n", appName, version)
			return err
		},
	})
	return cmd
}

func readOptions(flags *pflag.FlagSet) (options, error) {
	v := viper.New()
	v.SetEnvPrefix("KMP")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_DOT_"))
	v.AutomaticEnv()
	var bindErr error
	flags.VisitAll(func(f *pflag.Flag) {
		switch f.Name {
		case "config", "help", "version":
			return
		}
		key := strings.Replace(f.Name, "log-", "log.", 1)
		bindErr = errors.Join(bindErr, v.BindPFlag(key, f))
	})
	if bindErr != nil {
		return options{}, bindErr
	}

	path, err := flags.GetString("config")
	if err != nil {
		return options{}, err
	}
	if flags.Changed("config") {
		v.SetConfigType("yaml")
		v.SetConfigFile(path)
	} else {
		v.SetConfigName(appName)
		v.AddConfigPath("/etc/knp")
		v.AddConfigPath("/etc/kmp")
		if home, err := os.UserHomeDir(); err == nil {
			v.AddConfigPath(home)
		}
		v.AddConfigPath(".")
	}
	if err := v.ReadInConfig(); err != nil {
		var missing viper.ConfigFileNotFoundError
		if flags.Changed("config") || !errors.As(err, &missing) {
			return options{}, fmt.Errorf("read configuration: %w", err)
		}
	}
	var o options
	if err := v.UnmarshalExact(&o); err != nil {
		return o, fmt.Errorf("decode configuration: %w", err)
	}
	// KUBECONFIG outranks the YAML file and can name several paths. Leave
	// ExplicitPath empty so client-go merges them using its own loading rules.
	if os.Getenv("KUBECONFIG") != "" && os.Getenv("KMP_KUBE_CONFIG") == "" && !flags.Changed("kube-config") {
		o.Kubeconfig = ""
	}
	if o.Cluster == "" {
		return o, errors.New("cluster name is required")
	}
	if o.Location != "" && o.Zone != "" && o.Location != o.Zone {
		return o, errors.New("--zone and --location specify different locations")
	}
	if o.Location == "" {
		o.Location = o.Zone
	}
	if o.HealthPort < 0 || o.HealthPort > 65535 {
		return o, errors.New("healthcheck-port must be in 0..65535")
	}
	if o.ResyncInterval < 0 || int64(o.ResyncInterval) > math.MaxInt64/int64(time.Second) {
		return o, errors.New("resync-interval is outside the supported duration range")
	}
	return o, nil
}

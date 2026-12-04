// Package cmd configures and runs the kube-named-ports controller.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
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
	APIServer       string   `mapstructure:"api-server"`
	Kubeconfig      string   `mapstructure:"kube-config"`
	DryRun          bool     `mapstructure:"dry-run"`
	HealthPort      int      `mapstructure:"healthcheck-port"`
	ResyncInterval  int      `mapstructure:"resync-interval"`
	LeaderElect     bool     `mapstructure:"leader-elect"`
	WatchNamespaces []string `mapstructure:"watch-namespaces"`
	LeaderNamespace string   `mapstructure:"leader-election-namespace"`
	MetricsAddress  string   `mapstructure:"metrics-bind-address"`
	Log             logOptions
}

// Execute runs the CLI until the controller stops or ctx is canceled.
func Execute(ctx context.Context) error { return newCommand(run).ExecuteContext(ctx) }

func newCommand(start func(context.Context, options) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:           appName,
		Short:         "Manage named ports on GKE instance groups using Service annotations",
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
	f.StringP("config", "c", "", "Path to a YAML configuration file")
	f.StringP("cluster", "n", "", "GKE cluster name (required)")
	f.StringP("project", "j", "", "Google Cloud project ID (read from instance metadata if omitted)")
	f.String("location", "", "Region or zone of the GKE control plane (discovered if omitted)")
	f.StringP("zone", "z", "", "Alias for --location")
	f.StringP("api-server", "s", "", "Override the Kubernetes API server URL")
	f.StringP("kube-config", "k", "", "Path to a kubeconfig file (uses standard Kubernetes loading rules if omitted)")
	f.BoolP("dry-run", "d", false, "Log proposed named port changes without applying them")
	f.IntP("healthcheck-port", "p", 0, "HTTP port for /health and /readyz (0 disables probes)")
	f.IntP("resync-interval", "i", 900, "Seconds between checks for changes in Compute Engine (0 disables periodic checks)")
	f.StringSlice("watch-namespaces", nil, "Namespaces allowed to declare named ports (comma-separated or repeated, defaults to all namespaces)")
	f.Bool("leader-elect", false, "Elect a leader among replicas using a Kubernetes Lease")
	f.String("leader-election-namespace", "", "Namespace for the leader election Lease (defaults to the Pod's namespace)")
	f.String("metrics-bind-address", "0", "HTTP address for Prometheus metrics (0 disables metrics)")
	f.StringP("log-level", "v", "debug", "Log level (trace, debug, info, warning, error, fatal, panic)")
	f.StringP("log-output", "o", "stderr", "Log destination (stderr, stdout, syslog)")
	f.StringP("log-server", "r", "", "Syslog server address (host:port) for UDP logging")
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
	if err := bindWatchNamespaces(v, flags); err != nil {
		return options{}, err
	}
	if err := bindOptions(v, flags); err != nil {
		return options{}, err
	}
	var o options
	if err := v.UnmarshalExact(&o); err != nil {
		return o, fmt.Errorf("decode configuration: %w", err)
	}
	// KUBECONFIG takes precedence over the YAML file and can list multiple paths. Leave
	// ExplicitPath empty so client-go merges them using its own loading rules.
	if os.Getenv("KUBECONFIG") != "" && os.Getenv("KMP_KUBE_CONFIG") == "" && !flags.Changed("kube-config") {
		o.Kubeconfig = ""
	}
	if o.Cluster == "" {
		return o, errors.New("cluster name is required")
	}
	// Resolve both aliases together so a lower-priority source cannot override either one.
	if loc, zone := flags.Lookup("location"), flags.Lookup("zone"); loc.Changed || zone.Changed {
		o.Location, o.Zone = loc.Value.String(), zone.Value.String()
	} else if loc, zone := os.Getenv("KMP_LOCATION"), os.Getenv("KMP_ZONE"); loc != "" || zone != "" {
		o.Location, o.Zone = loc, zone
	}
	if o.Location != "" && o.Zone != "" && o.Location != o.Zone {
		return o, errors.New("--zone and --location specify different locations")
	}
	if o.Location == "" {
		o.Location = o.Zone
	}
	if o.HealthPort < 0 || o.HealthPort > 65535 {
		return o, errors.New("healthcheck-port must be between 0 and 65535")
	}
	if o.ResyncInterval < 0 || int64(o.ResyncInterval) > math.MaxInt64/int64(time.Second) {
		return o, errors.New("resync-interval must be a nonnegative number of seconds that fits in a Go duration")
	}
	return o, nil
}

func bindOptions(v *viper.Viper, flags *pflag.FlagSet) error {
	fileKeys := v.AllKeys()
	var err error
	flags.VisitAll(func(f *pflag.Flag) {
		if err != nil || f.Name == "config" || f.Name == "help" || f.Name == "version" {
			return
		}
		key := strings.Replace(f.Name, "log-", "log.", 1)
		// Validate the selected value before Viper applies flag defaults or converts
		// an empty string to false or a fractional interval to zero.
		value := v.Get(key)
		if !f.Changed && (value != nil || slices.Contains(fileKeys, key)) {
			switch f.Value.Type() {
			case "bool":
				_, err = strconv.ParseBool(fmt.Sprint(value))
			case "int":
				_, err = strconv.ParseInt(fmt.Sprint(value), 0, strconv.IntSize)
			}
			if err != nil {
				err = fmt.Errorf("invalid %s: %w", key, err)
				return
			}
		}
		err = v.BindPFlag(key, f)
	})
	return err
}

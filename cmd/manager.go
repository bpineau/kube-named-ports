package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/bpineau/kube-named-ports/internal/controller"
	"github.com/bpineau/kube-named-ports/internal/gcp"
)

func run(ctx context.Context, o options) error {
	logger, closer, err := o.Log.logger()
	if err != nil {
		return err
	}
	if closer != nil {
		defer func() { _ = closer.Close() }()
	}
	ctrl.SetLogger(logger)

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = o.Kubeconfig
	overrides := &clientcmd.ConfigOverrides{}
	overrides.ClusterInfo.Server = o.APIServer
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return fmt.Errorf("load Kubernetes client configuration: %w", err)
	}
	if config.BearerTokenFile == podTokenFile {
		if err := o.resolvePodCluster(ctx); err != nil {
			return err
		}
	}
	config.UserAgent = appName + "/" + version
	groups, err := gcp.New(ctx, o.Project, o.Location, o.Cluster, o.DryRun)
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(config, o.managerOptions())
	if err != nil {
		return fmt.Errorf("create controller manager: %w", err)
	}
	if err := setupManager(ctx, mgr, time.Duration(o.ResyncInterval)*time.Second, groups); err != nil {
		return err
	}
	return mgr.Start(ctx)
}

func (o options) managerOptions() ctrl.Options {
	probes := "0"
	if o.HealthPort != 0 {
		probes = ":" + strconv.Itoa(o.HealthPort)
	}
	opts := ctrl.Options{
		HealthProbeBindAddress:  probes,
		LivenessEndpointName:    "/health",
		LeaderElection:          o.LeaderElect,
		LeaderElectionID:        "kube-named-ports.io",
		LeaderElectionNamespace: o.LeaderNamespace,
		Metrics:                 metricsserver.Options{BindAddress: o.MetricsAddress},
	}
	if len(o.WatchNamespaces) > 0 {
		opts.Cache.DefaultNamespaces = make(map[string]cache.Config, len(o.WatchNamespaces))
		for _, ns := range o.WatchNamespaces {
			opts.Cache.DefaultNamespaces[ns] = cache.Config{}
		}
	}
	return opts
}

func setupManager(ctx context.Context, mgr ctrl.Manager, interval time.Duration, groups controller.GroupSyncer) error {
	r := controller.Reconciler{Reader: mgr.GetClient(), Groups: groups, Interval: interval}
	if err := r.SetupWithManager(ctx, mgr); err != nil {
		return fmt.Errorf("register Service controller: %w", err)
	}
	informer, err := mgr.GetCache().GetInformer(ctx, &corev1.Service{}, cache.BlockUntilSynced(false))
	if err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("services", func(_ *http.Request) error {
		if !informer.HasSynced() {
			return errors.New("waiting for the Service cache to synchronize")
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type updates chan map[string]int64

func (ch updates) Sync(ctx context.Context, ports map[string]int64, _ func(context.Context) (map[string]int64, error)) error {
	select {
	case ch <- ports:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run both replicas with the RBAC rules from the deployment manifest.
func TestManagerWatchesServices(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run with a local API server")
	}
	for _, tc := range []struct {
		name, dir  string
		restricted bool
	}{{"cluster-wide", "../deploy", false}, {"restricted", "../examples/restricted", true}} {
		t.Run(tc.name, func(t *testing.T) { testManagerWatchesServices(t, tc.dir, tc.restricted) })
	}
}

func testManagerWatchesServices(t *testing.T, dir string, restricted bool) {
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	c, err := client.New(cfg, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	kubectl := filepath.Join(os.Getenv("KUBEBUILDER_ASSETS"), "kubectl")
	manifest, err := exec.CommandContext(ctx, kubectl, "kustomize", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("render %s: %v: %s", dir, err, manifest)
	}
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	for {
		var obj unstructured.Unstructured
		err := decoder.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Create(ctx, &obj); err != nil {
			t.Fatalf("install %s %s: %v", obj.GetKind(), obj.GetName(), err)
		}
	}
	controllerConfig := rest.CopyConfig(cfg)
	controllerConfig.Impersonate.UserName = "system:serviceaccount:kube-named-ports:kube-named-ports"
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	var deployment appsv1.Deployment
	if err := c.Get(ctx, client.ObjectKey{Namespace: "kube-named-ports", Name: "kube-named-ports"}, &deployment); err != nil {
		t.Fatal(err)
	}
	var opts options
	command := newCommand(func(_ context.Context, o options) error { opts = o; return nil })
	command.SetArgs(deployment.Spec.Template.Spec.Containers[0].Args)
	if err := command.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	opts.HealthPort, opts.LeaderNamespace = addr.Port, deployment.Namespace

	if restricted {
		scoped, err := client.New(controllerConfig, client.Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range [][]client.ListOption{nil, {client.InNamespace(deployment.Namespace)}} {
			if err := scoped.List(ctx, &corev1.ServiceList{}, scope...); !apierrors.IsForbidden(err) {
				t.Fatalf("expected the ServiceAccount to be denied access outside its scope, got %v", err)
			}
		}
		outside := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "outside", Namespace: deployment.Namespace, Annotations: map[string]string{"kube-named-ports.io/port-map": `{"http":9999}`}},
			Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
		}
		if err := c.Create(ctx, outside); err != nil {
			t.Fatal(err)
		}
	}
	ch, stopLeader := startReplica(t, ctx, controllerConfig, opts)
	await := func(ch updates, want map[string]int64) {
		t.Helper()
		for {
			select {
			case ports, active := <-ch:
				if !active {
					t.Fatal("manager stopped before reporting the expected ports")
				}
				if maps.Equal(ports, want) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %v", want)
			}
		}
	}
	create := func(name, raw string) *corev1.Service {
		t.Helper()
		s := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Namespace:   "default",
				Annotations: map[string]string{"kube-named-ports.io/port-map": raw},
			},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
		}
		if err := c.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := create("base", `{"http":80}`)
	await(ch, map[string]int64{"http": 80})
	for _, path := range []string{"/health", "/readyz"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr.String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s returned %s", path, resp.Status)
		}
	}
	extra := create("extra", `{"tls":443}`)
	await(ch, map[string]int64{"http": 80, "tls": 443})
	base.Annotations = nil
	if err := c.Update(ctx, base); err != nil {
		t.Fatal(err)
	}
	await(ch, map[string]int64{"tls": 443})
	base.Annotations = map[string]string{"kube-named-ports.io/port-map": `{"web":8080}`}
	if err := c.Update(ctx, base); err != nil {
		t.Fatal(err)
	}
	await(ch, map[string]int64{"web": 8080, "tls": 443})
	extra.Annotations = map[string]string{"kube-named-ports.io/port-map": `{"tls":"https"}`}
	extra.Spec.Type = corev1.ServiceTypeNodePort
	extra.Spec.Ports[0].Name = "https"
	if err := c.Update(ctx, extra); err != nil {
		t.Fatal(err)
	}
	await(ch, map[string]int64{"web": 8080, "tls": int64(extra.Spec.Ports[0].NodePort)})
	newPort := int32(31001)
	if extra.Spec.Ports[0].NodePort == newPort {
		newPort++
	}
	extra.Spec.Ports[0].NodePort = newPort
	if err := c.Update(ctx, extra); err != nil {
		t.Fatal(err)
	}
	await(ch, map[string]int64{"web": 8080, "tls": int64(newPort)})
	if err := c.Delete(ctx, extra); err != nil {
		t.Fatal(err)
	}
	await(ch, map[string]int64{"web": 8080})

	opts.HealthPort = 0
	standby, _ := startReplica(t, ctx, controllerConfig, opts)
	create("metrics", `{"metrics":9090}`)
	want := map[string]int64{"web": 8080, "metrics": 9090}
	await(ch, want)
	select {
	case <-standby:
		t.Fatal("standby reconciled while the original leader held the Lease")
	default:
	}
	stopLeader()
	await(standby, want)
}

func startReplica(t *testing.T, ctx context.Context, cfg *rest.Config, opts options) (updates, context.CancelFunc) {
	t.Helper()
	managerOptions := opts.managerOptions()
	// Deployed replicas run in separate processes, each with its own metrics registry.
	managerOptions.Controller.SkipNameValidation = new(true)
	managerOptions.LeaseDuration = new(4 * time.Second)
	managerOptions.RenewDeadline = new(2 * time.Second)
	managerOptions.RetryPeriod = new(400 * time.Millisecond)
	mgr, err := ctrl.NewManager(cfg, managerOptions)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(updates, 10)
	if err := setupManager(ctx, mgr, 0, ch); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- mgr.Start(ctx)
		close(ch)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("manager did not shut down")
		}
	})
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		t.Fatal("replica failed to synchronize its Service cache")
	}
	return ch, stop
}

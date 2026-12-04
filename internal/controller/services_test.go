package controller

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func service(name string, annotations map[string]string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: annotations}}
}

type recordSync struct {
	ports map[string]int64
	calls int
	err   error
}

func (s *recordSync) Sync(_ context.Context, ports map[string]int64, _ func(context.Context) (map[string]int64, error)) error {
	s.ports = maps.Clone(ports)
	s.calls++
	return s.err
}

func TestReconcileRetriesAfterCacheAndCloudErrors(t *testing.T) {
	cacheErr := errors.New("Service cache unavailable")
	cloudErr := errors.New("instance group unavailable")
	svc := service("web", map[string]string{portMap: `{"web":80}`})
	listErr := cacheErr
	c := fake.NewClientBuilder().WithObjects(svc).
		WithIndex(&corev1.Service{}, declarationIndex, indexDeclaration).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if listErr != nil {
					return listErr
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	syncer := &recordSync{err: cloudErr}
	r := Reconciler{Reader: c, Groups: syncer, Interval: time.Minute}
	check := func(wantErr error, wantDelay time.Duration, wantCalls int) {
		t.Helper()
		result, err := r.Reconcile(t.Context(), ctrl.Request{})
		if !errors.Is(err, wantErr) || result.RequeueAfter != wantDelay || syncer.calls != wantCalls {
			t.Fatalf("reconcile returned %v, %v after %d cloud calls; want delay %v, error %v and %d calls", result, err, syncer.calls, wantDelay, wantErr, wantCalls)
		}
	}
	check(cacheErr, 0, 0)
	listErr = nil
	check(cloudErr, 0, 1)
	syncer.err = nil
	check(nil, time.Minute, 2)
}

func TestServiceUpdatesAffectingDeclarations(t *testing.T) {
	base := service("gateway", map[string]string{portMap: `{"web":"http"}`})
	base.Spec.Ports = []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31080}}
	now := metav1.Now()
	for _, tc := range []struct {
		name string
		edit func(*corev1.Service)
		want bool
	}{
		{"unrelated annotation", func(s *corev1.Service) { s.Annotations["example.com/owner"] = "ops" }, false},
		{"Service port number", func(s *corev1.Service) { s.Spec.Ports[0].Port++ }, false},
		{"last declaration removed", func(s *corev1.Service) { s.Annotations = nil }, true},
		{"port map changed", func(s *corev1.Service) { s.Annotations[portMap] = `{"tls":443}` }, true},
		{"empty port name added", func(s *corev1.Service) { s.Annotations[portName] = "" }, true},
		{"port value added", func(s *corev1.Service) { s.Annotations[portValue] = "443" }, true},
		{"Service starts terminating", func(s *corev1.Service) { s.DeletionTimestamp = &now }, true},
		{"referenced port renamed", func(s *corev1.Service) { s.Spec.Ports[0].Name = "https" }, true},
		{"referenced port removed", func(s *corev1.Service) { s.Spec.Ports = nil }, true},
		{"NodePort reassigned", func(s *corev1.Service) { s.Spec.Ports[0].NodePort++ }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := base.DeepCopy()
			tc.edit(next)
			if got := serviceUpdated(event.UpdateEvent{ObjectOld: base, ObjectNew: next}); got != tc.want {
				t.Errorf("update accepted = %t, want %t", got, tc.want)
			}
		})
	}
	old := base.DeepCopy()
	old.Annotations = map[string]string{portName: "web", portValue: "80"}
	next := old.DeepCopy()
	next.Spec.Ports[0].NodePort++
	if serviceUpdated(event.UpdateEvent{ObjectOld: old, ObjectNew: next}) {
		t.Error("a NodePort change triggered reconciliation of a fixed port declaration")
	}
}

func TestReconcileUsesCurrentDeclarations(t *testing.T) {
	first := service("first", map[string]string{portMap: `{"web":80,"shared":53,"old":8080}`, portName: "web", portValue: "443"})
	second := service("second", map[string]string{portMap: `{"shared":54,"dns":53}`})
	invalid := service("invalid", map[string]string{portMap: `{"broken":65536}`})
	c := fake.NewClientBuilder().WithObjects(first, second, invalid).
		WithIndex(&corev1.Service{}, declarationIndex, indexDeclaration).Build()
	syncer := new(recordSync)
	r := Reconciler{Reader: c, Groups: syncer, Interval: time.Minute}
	check := func(want map[string]int64) {
		t.Helper()
		result, err := r.Reconcile(t.Context(), ctrl.Request{})
		if err != nil || result.RequeueAfter != time.Minute || !maps.Equal(syncer.ports, want) {
			t.Fatalf("reconcile = %v, %v, ports %v; want %v", result, err, syncer.ports, want)
		}
	}
	check(map[string]int64{"web": 443, "old": 8080, "dns": 53})
	if err := c.Delete(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	check(map[string]int64{"shared": 54, "dns": 53})
	second.Annotations = nil
	if err := c.Update(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	before := syncer.calls
	_, err := r.Reconcile(t.Context(), ctrl.Request{})
	if err != nil || before != syncer.calls {
		t.Fatalf("got %d additional cloud calls after removing the last declaration, error %v", syncer.calls-before, err)
	}
}

func TestInvalidAnnotations(t *testing.T) {
	for _, annotations := range []map[string]string{
		{portMap: "null"}, {portMap: "{"}, {portName: "web"}, {portValue: "80"},
		{portName: "Web", portValue: "80"}, {portName: "1web", portValue: "80"}, {portName: "web-", portValue: "80"},
		{portName: "web", portValue: "0"}, {portMap: `{"web":65536}`}, {portMap: `{"http":1.5}`},
		{portName: "web", portValue: "http"}, {portMap: `{"web":""}`},
	} {
		if _, err := declaredPorts(service("invalid", annotations)); err == nil {
			t.Errorf("accepted %v", annotations)
		}
	}
}

func TestPortMapRejectsDuplicateNames(t *testing.T) {
	for _, raw := range []string{`{"web":80,"web":443}`, `{"web":80,"w\u0065b":443}`} {
		if ports, err := declaredPorts(service("duplicate", map[string]string{portMap: raw})); err == nil {
			t.Errorf("accepted a port map with duplicate names: %v", ports)
		}
	}
}

func TestFailingGroupCannotPostponeHealthyGroupDriftChecks(t *testing.T) {
	const interval = 10 * time.Second
	req := ctrl.Request{}
	limiter := retryLimiter(interval)
	for range 25 {
		if delay := limiter.When(req); delay > interval {
			t.Fatalf("group failure postponed cluster reconciliation by %v, interval %v", delay, interval)
		}
	}
	if retryLimiter(0) != nil {
		t.Fatal("event-only mode should use the default controller retry policy")
	}
}

package controller

import (
	"context"
	"maps"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func service(name string, annotations map[string]string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: annotations}}
}

type recordSync struct {
	ports map[string]int64
	calls int
}

func (s *recordSync) Sync(_ context.Context, ports map[string]int64) error {
	s.ports = maps.Clone(ports)
	s.calls++
	return nil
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
		t.Fatalf("no declarations should avoid cloud calls; calls %d, err %v", syncer.calls, err)
	}
}

func TestInvalidAnnotations(t *testing.T) {
	for _, annotations := range []map[string]string{
		{portMap: "null"}, {portMap: "{"}, {portName: "web"}, {portValue: "80"},
		{portName: "Web", portValue: "80"}, {portName: "1web", portValue: "80"}, {portName: "web-", portValue: "80"},
		{portName: "web", portValue: "0"}, {portMap: `{"web":65536}`}, {portMap: `{"http":1.5}`},
	} {
		if _, err := declaredPorts(annotations); err == nil {
			t.Errorf("accepted %v", annotations)
		}
	}
}

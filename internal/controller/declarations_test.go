package controller

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
)

func TestPortMapFollowsAllocatedNodePorts(t *testing.T) {
	svc := service("web", map[string]string{portMap: `{"web":"http","metrics":31090}`})
	svc.Spec.Ports = []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31234}}
	for _, n := range []int32{31234, 31345, 0} {
		svc.Spec.Ports[0].NodePort = n
		got := desiredPorts([]corev1.Service{*svc}, logr.Discard())
		want := map[string]int64{"web": int64(n), "metrics": 31090}
		if n == 0 {
			want = nil
		}
		if !maps.Equal(got, want) {
			t.Errorf("nodePort %d: got %v, want %v", n, got, want)
		}
	}
	svc.Spec.Ports[0].Name = "https"
	svc.Spec.Ports[0].NodePort = 31234
	if got := desiredPorts([]corev1.Service{*svc}, logr.Discard()); len(got) != 0 {
		t.Errorf("resolved a missing Service port: %v", got)
	}
	svc.Annotations[portName], svc.Annotations[portValue] = "web", "32000"
	if got := desiredPorts([]corev1.Service{*svc}, logr.Discard()); !maps.Equal(got, map[string]int64{"web": 32000, "metrics": 31090}) {
		t.Errorf("explicit port did not override the reference: %v", got)
	}
}

func TestConflictIdentifiesBothServicesAndPortNumbers(t *testing.T) {
	first := service("gateway", map[string]string{portMap: `{"web":31111}`})
	first.Namespace = "platform"
	second := service("gateway", map[string]string{portMap: `{"web":32222,"tls":30443}`})
	second.Namespace = "apps"
	var out bytes.Buffer
	log := logr.FromSlogHandler(slog.NewJSONHandler(&out, nil))
	got := desiredPorts([]corev1.Service{*first, *second}, log)
	if !maps.Equal(got, map[string]int64{"tls": 30443}) {
		t.Fatalf("ports = %v", got)
	}
	var entry struct {
		Name, Service, OtherService string
		Port, OtherPort             int64
	}
	if err := json.Unmarshal(out.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	reported := map[string]int64{entry.Service: entry.Port, entry.OtherService: entry.OtherPort}
	if entry.Name != "web" || !maps.Equal(reported, map[string]int64{"platform/gateway": 31111, "apps/gateway": 32222}) {
		t.Errorf("unexpected conflict report: %s", &out)
	}
}

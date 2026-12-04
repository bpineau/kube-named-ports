package gcp

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/bpineau/kube-named-ports/internal/controller"
)

func TestServiceDeletedDuringZonalOperation(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web", Namespace: "default",
			Annotations: map[string]string{"kube-named-ports.io/port-map": `{"web":30080}`},
		},
	}
	k8s := fake.NewClientBuilder().WithObjects(svc).WithIndex(&corev1.Service{}, "namedPortDeclaration", func(obj client.Object) []string {
		if len(obj.GetAnnotations()) > 0 {
			return []string{"present"}
		}
		return nil
	}).Build()
	const second = "/compute/v1/projects/test/zones/us-central1-b/instanceGroups/later"
	var deleted, readSecond atomic.Bool
	g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + poolList:
			_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q,%q]}]}`, groupPath, second)
		case "GET " + groupPath:
			_, _ = fmt.Fprint(w, `{"fingerprint":"djE=","namedPorts":[]}`)
		case "POST " + groupPath + "/setNamedPorts":
			_, _ = fmt.Fprint(w, `{"name":"change","status":"PENDING"}`)
		case "POST " + opPath:
			if err := k8s.Delete(t.Context(), svc); err != nil {
				t.Error(err)
			}
			deleted.Store(true)
			_, _ = fmt.Fprint(w, `{"name":"change","status":"DONE"}`)
		case "GET " + second:
			readSecond.Store(true)
			_, _ = fmt.Fprint(w, `{"fingerprint":"djE=","namedPorts":[{"name":"web","port":30443}]}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	g.location = "us-central1"
	rec := &controller.Reconciler{Reader: k8s, Groups: g}
	for range 2 {
		if _, err := rec.Reconcile(t.Context(), ctrl.Request{}); err != nil {
			t.Fatal(err)
		}
	}
	if !deleted.Load() || !readSecond.Load() {
		t.Fatal("expected the Service to be deleted during the first operation and the second group to be read afterward")
	}
}

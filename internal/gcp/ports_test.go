package gcp

import (
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
)

func TestMergePortsCollapsesOnlyManagedDuplicates(t *testing.T) {
	current := []*compute.NamedPort{
		{Name: "web", Port: 80}, {Name: "other", Port: 41},
		{Name: "web", Port: 80}, {Name: "other", Port: 42}, {Name: "other", Port: 41},
	}
	desired := map[string]int64{"web": 80}
	merged, changed := mergePorts(current, desired)
	if !changed {
		t.Fatal("duplicate entries for a managed port did not trigger an update")
	}
	type pair struct {
		name string
		port int64
	}
	counts := make(map[pair]int)
	for _, p := range merged {
		counts[pair{p.Name, p.Port}]++
	}
	want := map[pair]int{{"web", 80}: 1, {"other", 41}: 2, {"other", 42}: 1}
	if !maps.Equal(counts, want) {
		t.Errorf("merged port counts = %v, want %v", counts, want)
	}
	if _, changed := mergePorts(merged, desired); changed {
		t.Error("identical declarations triggered another update")
	}
}

func TestWaitOperationFailures(t *testing.T) {
	ref := groupRef{project: "test", zone: "us-central1-a"}
	for _, tc := range []struct {
		name string
		op   compute.Operation
		want string
	}{
		{"missing poll target", compute.Operation{Status: "PENDING"}, "missing operation name"},
		{"HTTP failure in completed operation", compute.Operation{Name: "change", Status: "DONE", HttpErrorStatusCode: 409, HttpErrorMessage: "conflict"}, "409: conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected poll of %s", r.URL.Path)
				http.NotFound(w, r)
			})
			if err := g.waitOperation(t.Context(), ref, &tc.op); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("operation error = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("poll denied", func(t *testing.T) {
		g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != opPath {
				t.Errorf("unexpected poll: %s %s", r.Method, r.URL.Path)
			}
			http.Error(w, "permission denied", http.StatusForbidden)
		})
		err := g.waitOperation(t.Context(), ref, &compute.Operation{Name: "change", Status: "RUNNING"})
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusForbidden {
			t.Errorf("operation error = %v, want HTTP 403", err)
		}
	})
}

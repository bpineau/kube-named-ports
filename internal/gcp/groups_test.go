package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/api/compute/v1"
	"google.golang.org/api/container/v1"
	"google.golang.org/api/option"
)

const (
	clusterList = "/v1/projects/test/locations/-/clusters"
	poolList    = "/v1/projects/test/locations/us-central1/clusters/example/nodePools"
	managerPath = "/compute/v1/projects/test/zones/us-central1-a/instanceGroupManagers/pool"
	groupPath   = "/compute/v1/projects/test/zones/us-central1-a/instanceGroups/backing"
	opPath      = "/compute/v1/projects/test/zones/us-central1-a/operations/change/wait"
)

func testGroups(t *testing.T, handler http.HandlerFunc) *Groups {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	opts := []option.ClientOption{option.WithEndpoint(server.URL + "/"), option.WithoutAuthentication()}
	gke, err := container.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	gce, err := compute.NewService(t.Context(), option.WithEndpoint(server.URL+"/compute/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	return &Groups{gke: gke, compute: gce, project: "test", cluster: "example"}
}

func syncPorts(t *testing.T, g *Groups, ports map[string]int64) error {
	t.Helper()
	return g.Sync(t.Context(), ports, func(context.Context) (map[string]int64, error) {
		return ports, nil
	})
}

func TestSyncAgainstGoogleAPI(t *testing.T) {
	for _, mode := range []string{"apply", "dry run", "already set", "conflict", "operation failed"} {
		t.Run(mode, func(t *testing.T) {
			writes, waits := 0, 0
			fingerprint := "djE="
			existing := []string{`{"name":"web","port":8080}`, `{"name":"other","port":41}`, `{"name":"other","port":42}`}
			if mode == "already set" {
				existing[0] = `{"name":"web","port":443}`
			}
			g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET " + clusterList:
					_, _ = fmt.Fprint(w, `{"clusters":[{"name":"example","location":"us-central1"}]}`)
				case "GET " + poolList:
					managerURL := "https://www.googleapis.com" + managerPath
					_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q,%q]}]}`, managerURL, managerURL)
				case "GET " + managerPath:
					_, _ = fmt.Fprintf(w, `{"instanceGroup":%q}`, "https://www.googleapis.com"+groupPath)
				case "GET " + groupPath:
					_, _ = fmt.Fprintf(w, `{"fingerprint":%q,"namedPorts":[%s]}`, fingerprint, strings.Join(existing, ","))
				case "POST " + groupPath + "/setNamedPorts":
					writes++
					var body compute.InstanceGroupsSetNamedPortsRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					var pairs []string
					for _, p := range body.NamedPorts {
						pairs = append(pairs, fmt.Sprintf("%s:%d", p.Name, p.Port))
					}
					want := []string{"other:41", "other:42", "web:443"}
					if writes == 2 {
						want = append(want, "concurrent:80")
					}
					slices.Sort(want)
					slices.Sort(pairs)
					if body.Fingerprint != fingerprint || !slices.Equal(pairs, want) {
						t.Errorf("write %d: fingerprint %q, ports %v; want %q, %v", writes, body.Fingerprint, pairs, fingerprint, want)
					}
					if mode == "conflict" && writes == 1 {
						fingerprint = "djI="
						existing = append(existing, `{"name":"concurrent","port":80}`)
						http.Error(w, `{"error":{"code":412,"message":"conditionNotMet"}}`, http.StatusPreconditionFailed)
						return
					}
					_, _ = fmt.Fprint(w, `{"name":"change","status":"PENDING"}`)
				case "POST " + opPath:
					waits++
					switch {
					case mode == "operation failed":
						_, _ = fmt.Fprint(w, `{"name":"change","status":"DONE","error":{"errors":[{"code":"QUOTA_EXCEEDED","message":"quota"}]}}`)
					case waits == 1:
						_, _ = fmt.Fprint(w, `{"name":"change","status":"RUNNING"}`)
					default:
						_, _ = fmt.Fprint(w, `{"name":"change","status":"DONE"}`)
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			g.dryRun = mode == "dry run"
			sync := func() error { return syncPorts(t, g, map[string]int64{"web": 443}) }
			err := sync()
			if mode == "conflict" {
				if err == nil {
					t.Fatal("expected a failed precondition to trigger another reconciliation")
				}
				err = sync()
			}
			if mode == "operation failed" {
				if err == nil || !strings.Contains(err.Error(), "QUOTA_EXCEEDED") {
					t.Fatalf("operation error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			wantWrites, wantWaits := 1, 2
			switch mode {
			case "dry run", "already set":
				wantWrites, wantWaits = 0, 0
			case "conflict":
				wantWrites = 2
			case "operation failed":
				wantWaits = 1
			}
			if writes != wantWrites || waits != wantWaits {
				t.Errorf("writes %d, waits %d; want %d, %d", writes, waits, wantWrites, wantWaits)
			}
		})
	}
}

func TestUnsafeDiscoveryStopsBeforeCompute(t *testing.T) {
	for _, body := range []string{
		`{"clusters":[]}`,
		`{"clusters":[{"name":"example","location":"a"},{"name":"example","location":"b"}]}`,
		`{"clusters":[{"name":"example","location":"a"}],"missingZones":["b"]}`,
	} {
		g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != clusterList {
				t.Errorf("unexpected request %s", r.URL.Path)
			}
			_, _ = fmt.Fprint(w, body)
		})
		if err := syncPorts(t, g, map[string]int64{"web": 80}); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestRejectMalformedGroupURL(t *testing.T) {
	for _, raw := range []string{"", "bad", "%zz", "/projects/p/regions/r/instanceGroups/g", "/projects//zones/z/instanceGroups/g", "/projects/p/zones/z/instances/g", "/projects/p/zones/z/instanceGroups/.."} {
		if _, err := parseGroupRef(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestInvalidBackingGroupStopsSync(t *testing.T) {
	for _, tc := range []struct{ name, target, wantErr string }{
		{"missing instance group", "", "invalid zonal Compute resource"},
		{"regional resource", "/projects/test/regions/us-central1/instanceGroups/backing", "invalid zonal Compute resource"},
		{"manager returned as its own group", managerPath, "expected an instance group URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + poolList:
					_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q]}]}`, managerPath)
				case "GET " + managerPath:
					_, _ = fmt.Fprintf(w, `{"instanceGroup":%q}`, tc.target)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			g.location = "us-central1"
			if err := syncPorts(t, g, map[string]int64{"web": 80}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("sync with backing group %q returned %v, want %q", tc.target, err, tc.wantErr)
			}
		})
	}
}

func TestOneUnavailableGroupDoesNotBlockAnotherZone(t *testing.T) {
	second := "/compute/v1/projects/test/zones/us-central1-b/instanceGroups/replacement"
	var updated bool
	g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + poolList:
			_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q]},{"instanceGroupUrls":[%q]}]}`, groupPath, second)
		case "GET " + groupPath:
			http.NotFound(w, r)
		case "GET " + second:
			_, _ = fmt.Fprint(w, `{"fingerprint":"djE="}`)
		case "POST " + second + "/setNamedPorts":
			updated = true
			_, _ = fmt.Fprint(w, `{"name":"update","status":"DONE"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	g.location = "us-central1"
	err := syncPorts(t, g, map[string]int64{"web": 80})
	if err == nil || !strings.Contains(err.Error(), "404") || !updated {
		t.Fatalf("got error %v, group in second zone updated: %t", err, updated)
	}
}

func TestMissingFingerprintPreventsWrite(t *testing.T) {
	g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + poolList:
			_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q]}]}`, groupPath)
		case "GET " + groupPath:
			_, _ = fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	g.location = "us-central1"
	if err := syncPorts(t, g, map[string]int64{"web": 80}); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestServiceCacheErrorPreventsWrite(t *testing.T) {
	g := testGroups(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + poolList:
			_, _ = fmt.Fprintf(w, `{"nodePools":[{"instanceGroupUrls":[%q]}]}`, groupPath)
		case "GET " + groupPath:
			_, _ = fmt.Fprint(w, `{"fingerprint":"djE="}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	g.location = "us-central1"
	cacheErr := errors.New("Service cache unavailable")
	err := g.Sync(t.Context(), map[string]int64{"web": 80}, func(context.Context) (map[string]int64, error) {
		return nil, cacheErr
	})
	if !errors.Is(err, cacheErr) {
		t.Fatalf("sync error = %v, want %v", err, cacheErr)
	}
}

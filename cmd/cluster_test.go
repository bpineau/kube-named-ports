package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clusterMetadata() map[string]string {
	return map[string]string{
		"project/project-id":                   "project-a",
		"project/numeric-project-id":           "123456",
		"instance/attributes/cluster-name":     "example",
		"instance/attributes/cluster-location": "us-west1",
	}
}

func serveClusterMetadata(t *testing.T, fields map[string]string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			t.Error("missing Google metadata header")
		}
		key := strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/")
		value, ok := fields[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, value)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
}

func TestResolvePodCluster(t *testing.T) {
	serveClusterMetadata(t, clusterMetadata())
	for _, tc := range []struct{ project, want string }{{"", "project-a"}, {"project-a", "project-a"}, {"123456", "123456"}} {
		o := options{Project: tc.project, Cluster: "example"}
		if err := o.resolvePodCluster(t.Context()); err != nil {
			t.Fatal(err)
		}
		if o.Project != tc.want || o.Location != "us-west1" {
			t.Errorf("resolved project %q and location %q", o.Project, o.Location)
		}
	}
}

func TestPodCredentialsRejectUnverifiedTargetsBeforeGoogleClientsStart(t *testing.T) {
	for _, tc := range []struct {
		name, project, location, cluster string
		missing                          string
		external                         bool
		want                             string
	}{
		{name: "wrong project", project: "another", location: "us-west1", cluster: "example", want: "does not match"},
		{name: "wrong cluster", project: "project-a", location: "us-west1", cluster: "another", want: "does not match"},
		{name: "wrong location", project: "project-a", location: "us-west1-a", cluster: "example", want: "does not match"},
		{name: "missing project", cluster: "example", missing: "project/project-id", want: "project/project-id"},
		{name: "missing cluster name", project: "project-a", cluster: "example", missing: "instance/attributes/cluster-name", want: "cluster-name"},
		{name: "missing location", cluster: "example", missing: "instance/attributes/cluster-location", want: "cluster-location"},
		{name: "external kubeconfig", project: "project-a", location: "us-west1-a", cluster: "another", external: true, want: "initialize GKE client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := clusterMetadata()
			delete(fields, tc.missing)
			serveClusterMetadata(t, fields)
			dir := t.TempDir()
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(dir, "missing-adc.json"))
			body := `apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster: {server: https://kubernetes.invalid}
contexts:
- name: test
  context: {cluster: test, user: test}
users:
- name: test
  user:
    token: fixture
`
			if !tc.external {
				body += "    tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token\n"
			}
			path := filepath.Join(dir, "config")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			err := run(t.Context(), options{Kubeconfig: path, Project: tc.project, Location: tc.location, Cluster: tc.cluster, Log: logOptions{Level: "info", Output: "stderr"}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRejectBlankClusterMetadata(t *testing.T) {
	fields := clusterMetadata()
	fields["instance/attributes/cluster-location"] = " \n"
	serveClusterMetadata(t, fields)
	o := options{Cluster: "example"}
	err := o.resolvePodCluster(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cluster-location") {
		t.Fatalf("blank location returned %v", err)
	}
	if o.Project != "" || o.Location != "" {
		t.Errorf("accepted a partial cluster identity: project %q, location %q", o.Project, o.Location)
	}
}

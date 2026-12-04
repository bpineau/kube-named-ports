package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
)

// client-go sets BearerTokenFile to this path when it loads in-cluster credentials.
const podTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// resolvePodCluster checks explicit settings and fills in the Pod's project and
// control plane location before either Google API client can use the target.
func (o *options) resolvePodCluster(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	read := func(key string) (string, error) {
		value, err := metadata.GetWithContext(ctx, key)
		if err != nil {
			return "", fmt.Errorf("read GKE cluster identity from metadata %q: %w", key, err)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return "", fmt.Errorf("empty GKE cluster identity field %q", key)
		}
		return value, nil
	}

	projectKey := "project/project-id"
	if _, err := strconv.ParseUint(o.Project, 10, 64); err == nil {
		projectKey = "project/numeric-project-id"
	}
	project, err := read(projectKey)
	if err != nil {
		return err
	}
	name, err := read("instance/attributes/cluster-name")
	if err != nil {
		return err
	}
	location, err := read("instance/attributes/cluster-location")
	if err != nil {
		return err
	}
	if (o.Project != "" && o.Project != project) || o.Cluster != name || (o.Location != "" && o.Location != location) {
		return fmt.Errorf("configured GKE target (project %q, location %q, cluster %q) does not match the Pod's cluster (project %q, location %q, cluster %q)", o.Project, o.Location, o.Cluster, project, location, name)
	}
	o.Project, o.Location = project, location
	return nil
}

// Package gcp maintains named ports on the zonal instance groups of a GKE cluster.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/samber/lo"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/container/v1"
)

// Groups manages instance group named ports through the GKE and Compute Engine APIs.
type Groups struct {
	gke      *container.Service
	compute  *compute.Service
	project  string
	location string
	cluster  string
	dryRun   bool
}

// New initializes both clients with Application Default Credentials.
func New(ctx context.Context, project, location, cluster string, dryRun bool) (*Groups, error) {
	if project == "" {
		lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var err error
		project, err = metadata.ProjectIDWithContext(lookup)
		if err != nil {
			return nil, fmt.Errorf("read project ID from instance metadata (set --project to supply it explicitly): %w", err)
		}
	}
	gke, err := container.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize GKE client: %w", err)
	}
	gce, err := compute.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize Compute Engine client: %w", err)
	}
	return &Groups{gke: gke, compute: gce, project: project, location: location, cluster: cluster, dryRun: dryRun}, nil
}

func (g *Groups) clusterLocation(ctx context.Context) (string, error) {
	if g.location != "" {
		return g.location, nil
	}
	list, err := g.gke.Projects.Locations.Clusters.List("projects/" + g.project + "/locations/-").
		Fields("clusters(name,location),missingZones").Context(ctx).Do()
	if err != nil {
		return "", fmt.Errorf("discover GKE cluster: %w", err)
	}
	if len(list.MissingZones) > 0 {
		return "", fmt.Errorf("GKE could not search these zones: %v (specify --location)", list.MissingZones)
	}
	locations := lo.FilterMap(list.Clusters, func(c *container.Cluster, _ int) (string, bool) {
		return c.Location, c.Name == g.cluster && c.Location != ""
	})
	switch len(locations) {
	case 0:
		return "", fmt.Errorf("cluster %q not found in project %q", g.cluster, g.project)
	case 1:
		return locations[0], nil
	default:
		return "", fmt.Errorf("multiple locations contain a cluster named %q: %v (specify --location)", g.cluster, locations)
	}
}

// Sync rediscovers node pools on each pass to cover replacements and blue-green
// upgrades. If one instance group fails, Sync continues with the remaining groups.
func (g *Groups) Sync(ctx context.Context, ports map[string]int64, refresh func(context.Context) (map[string]int64, error)) error {
	urls, err := g.groupURLs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, raw := range urls {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := g.syncGroup(ctx, raw, ports, refresh); err != nil {
			errs = append(errs, fmt.Errorf("sync %s: %w", raw, err))
		}
	}
	return errors.Join(errs...)
}

func (g *Groups) groupURLs(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	location, err := g.clusterLocation(ctx)
	if err != nil {
		return nil, err
	}
	parent := fmt.Sprintf("projects/%s/locations/%s/clusters/%s", g.project, location, g.cluster)
	pools, err := g.gke.Projects.Locations.Clusters.NodePools.List(parent).
		Fields("nodePools(instanceGroupUrls)").Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("list node pools in %s: %w", parent, err)
	}
	urls := lo.FlatMap(pools.NodePools, func(pool *container.NodePool, _ int) []string {
		return pool.InstanceGroupUrls
	})
	return lo.Uniq(urls), nil
}

type groupRef struct {
	project, zone, kind, name string
}

func parseGroupRef(raw string) (groupRef, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return groupRef{}, err
	}
	path := strings.TrimPrefix(u.Path, "/")
	path = strings.TrimPrefix(path, "compute/v1/")
	parts := strings.Split(path, "/")
	if len(parts) != 6 || parts[0] != "projects" || parts[2] != "zones" || (parts[4] != "instanceGroupManagers" && parts[4] != "instanceGroups") {
		return groupRef{}, fmt.Errorf("invalid zonal Compute resource %q", raw)
	}
	for _, s := range []string{parts[1], parts[3], parts[5]} {
		if s == "" || s == "." || s == ".." {
			return groupRef{}, fmt.Errorf("invalid zonal Compute resource %q", raw)
		}
	}
	return groupRef{project: parts[1], zone: parts[3], kind: parts[4], name: parts[5]}, nil
}

func (g *Groups) instanceGroup(ctx context.Context, raw string) (groupRef, error) {
	ref, err := parseGroupRef(raw)
	if err != nil || ref.kind == "instanceGroups" {
		return ref, err
	}
	manager, err := g.compute.InstanceGroupManagers.Get(ref.project, ref.zone, ref.name).Fields("instanceGroup").Context(ctx).Do()
	if err != nil {
		return groupRef{}, fmt.Errorf("get instance group manager: %w", err)
	}
	group, err := parseGroupRef(manager.InstanceGroup)
	if err != nil {
		return groupRef{}, err
	}
	if group.kind != "instanceGroups" {
		return groupRef{}, fmt.Errorf("expected an instance group URL, got %q", manager.InstanceGroup)
	}
	return group, nil
}

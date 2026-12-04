# kube-named-ports

[![CI](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml/badge.svg)](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml)

Use Kubernetes Service annotations to manage Compute Engine named ports on a GKE cluster. By default, the controller watches Services in every namespace. It applies their declarations to each node pool's instance groups, including groups in different zones.

## Declare a named port

Annotate a Service with the named port that the load balancer should use to reach the backend on a node. To follow the NodePort that Kubernetes allocates, reference the Service port by name. In this example, the Compute Engine port named `web` follows the `nodePort` allocated to the Service port named `http`.

```yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  annotations:
    kube-named-ports.io/port-map: '{"web":"http"}'
spec:
  type: NodePort
  selector:
    app: web
  ports:
    - name: http
      port: 80
      targetPort: 8080
```

The controller follows changes to the allocated NodePort. A missing Service port or a port with no allocated NodePort makes the declaration invalid. Each JSON string is a Service port name and each JSON number is a literal port number. A single map can contain both. [Kubernetes NodePort Services](https://kubernetes.io/docs/concepts/services-networking/service/#type-nodeport)

```yaml
metadata:
  annotations:
    kube-named-ports.io/port-map: '{"web":"http","tls":30443}'
```

Port names must be lowercase RFC 1035 labels, 1 to 63 characters long. Port numbers must be between 1 and 65535. Each name can appear only once in the JSON object. For a single fixed port, you can also set `kube-named-ports.io/port-name: "web"` and `kube-named-ports.io/port-value: "30080"`. This pair takes precedence over a map entry with the same name. [Compute Engine named port fields](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts)

The controller logs invalid declarations and skips the affected Service. If two Services assign different numbers to the same name, the log entry identifies both Services by namespace and name and shows the number each declared. The controller continues to manage the other named ports.

A declaration replaces all port numbers for that name on each instance group. Other names keep all of their existing port numbers. Removing an annotation or deleting a Service leaves the last value in Compute Engine and stops the controller from managing it, unless another Service still declares the name. Anyone who can annotate a Service in a watched namespace can therefore change load balancer backends across the cluster. [Multiple port numbers for a named port](https://docs.cloud.google.com/compute/docs/instance-groups/adding-an-instance-group-to-a-load-balancer#multiple_port_numbers_for_a_named_port)

## Run locally

Build with Go 1.27. To preview changes, select a Kubernetes context for the target cluster and configure Google Application Default Credentials. Pass `--dry-run` to see which instance groups the controller would update. [Application Default Credentials](https://docs.cloud.google.com/docs/authentication/application-default-credentials)

```sh
make build
./kube-named-ports --cluster=example --project=example-project --location=us-central1 --dry-run
```

Set `--location` to the region or zone of the GKE control plane. The `--zone` flag is an alias. When running with an external kubeconfig, the controller searches the project for a cluster with that name if you omit the location. If several clusters match, specify the location. On GKE, the controller can read the project ID from the metadata server. For Kubernetes credentials, it uses the standard kubeconfig loading rules, including `KUBECONFIG`. [GKE cluster discovery](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters/list)

Changes to Service declarations trigger reconciliation. As long as at least one named port is active, the controller also checks for new node pools and changes in Compute Engine every 900 seconds by default. Set `--resync-interval=0` to disable periodic checks. The controller retries API errors with backoff.

Before each write, the controller rechecks the declarations in its Service cache and includes the instance group's fingerprint in the request. This lets Compute Engine reject concurrent updates made with an outdated fingerprint. The controller then waits for the zonal operation to finish. [GKE node pool instance groups](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools) · [Compute Engine fingerprints](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts) · [Zonal operations](https://docs.cloud.google.com/compute/docs/reference/rest/v1/zoneOperations/wait)

## Configuration

Run `kube-named-ports --help` for the full list of flags. Command-line flags take precedence over `KMP_` environment variables, which take precedence over the configuration file and built-in defaults. This order also applies when you use `zone` in one place and `location` in another. The controller validates the effective value of each boolean and integer option.

For example, set `KMP_RESYNC_INTERVAL=60` to check every minute or `KMP_LOG_DOT_LEVEL=info` to log at the info level. Use `--config=path.yaml` to select a configuration file. Without that flag, the controller looks for a configuration file named `kube-named-ports` with a supported extension, such as `.yaml`, in `/etc/knp`, `/etc/kmp`, your home directory, then the working directory. If you specify a file, the controller must be able to read it.

## Deploy on GKE

The example Deployment uses `ghcr.io/bpineau/kube-named-ports:v0.6.0` from GitHub Container Registry. Set `--cluster` to your cluster's name in `deploy/controller.yaml`, then run `kubectl apply -k deploy`. The image supports Linux on amd64 and arm64. Docker Hub also hosts it at `docker.io/bpineau/kube-named-ports:v0.6.0`. To use your own registry, build the Dockerfile from this checkout, push the image, and update the Deployment's image reference. [Deployment manifest](deploy/controller.yaml)

When using its mounted Kubernetes ServiceAccount token, the controller reads the cluster name, control plane location, and project from the GKE metadata server at startup. It fills in an omitted project or location and checks every explicitly configured value, including a project given by number. If metadata is unavailable or the target differs, startup fails, including in dry-run mode. With external kubeconfig credentials, select the context that corresponds to the GKE target. [GKE metadata endpoints](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/workload-identity#metadata_server)

The manifest creates a ServiceAccount and grants it permission to watch Services and participate in leader election using a Kubernetes Lease. The liveness probe uses `/health`. The readiness probe uses `/readyz` and succeeds once the Service cache has synchronized. To expose Prometheus metrics, set `--metrics-bind-address`.

Enable the Kubernetes Engine and Compute Engine APIs. Use Workload Identity Federation for GKE to grant the Deployment's ServiceAccount access to the target project. The controller uses the following Google Cloud permissions. [Authenticate GKE workloads](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)

| Permission | Purpose |
| --- | --- |
| `container.clusters.list` | Find the cluster when neither configuration nor Pod metadata supplies a location |
| `container.clusters.get` | List the cluster's node pools |
| `compute.instanceGroupManagers.get` | Find the instance group behind each managed instance group |
| `compute.instanceGroups.get` | Read the group's named ports and fingerprint |
| `compute.instanceGroups.update` | Update the group's named ports |
| `compute.zoneOperations.get` | Wait for the update to finish |

Dry runs require only the permissions for discovery and reads. [List node pools](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools/list) · [Get an instance group manager](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroupManagers/get) · [Get an instance group](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/get)

### Restrict which namespaces can declare ports

The release archives include both deployment examples. For a fresh, namespace-scoped installation, set the cluster name as described above, then run `kubectl apply -k examples/restricted`. The example watches only `default`. It grants the controller's ServiceAccount permission to list and watch Services there through a RoleBinding. Leader election still uses a Lease in the controller's own namespace. [Restricted deployment](examples/restricted/kustomization.yaml) · [Service reader binding](examples/restricted/service-reader.yaml)

To watch several namespaces, set `--watch-namespaces=apps,platform` and create the Service reader RoleBinding in each of those namespaces. The flag can also be repeated. In YAML, use `watch-namespaces: [apps, platform]`, or set `KMP_WATCH_NAMESPACES=apps,platform`. Omit the option for cluster-wide access. An explicitly empty list is invalid.

When switching an existing cluster-wide installation, apply the scoped configuration and remove the old `ClusterRoleBinding` named `kube-named-ports`. Applying the overlay alone leaves that previous grant in place. Ports previously managed on behalf of an excluded namespace keep their last values in Compute Engine unless another watched Service declares them. [Kubernetes RoleBinding scope](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#rolebinding-and-clusterrolebinding)

## Development and releases

```sh
make test      # Run unit and Google API contract tests with the race detector
make envtest   # Test Service watches and leader failover with a local Kubernetes API server
make lint      # Run golangci-lint v2
docker build -t kube-named-ports:local .
```

To test the release locally, run `goreleaser release --snapshot` with Docker running. GoReleaser creates Linux and macOS archives for amd64 and arm64, writes SHA-256 checksums to `dist/`, and loads both Linux images into Docker. For example, on an arm64 machine, run `docker run --rm --pull=never ghcr.io/bpineau/kube-named-ports:snapshot-arm64 version`.

Pushing a version tag such as `v0.6.0` runs the tests on the tagged commit, then publishes the archives and checksums to GitHub Releases and the multi-platform image to both GitHub Container Registry and Docker Hub. Both registries use the Git tag as the image tag. Stable releases also update `latest`. A tag such as `v0.6.0-rc.1` creates a GitHub prerelease. [GitHub Releases](https://github.com/bpineau/kube-named-ports/releases) · [GitHub Container Registry](https://github.com/bpineau/kube-named-ports/pkgs/container/kube-named-ports) · [Docker Hub](https://hub.docker.com/r/bpineau/kube-named-ports)

The release workflow uses its built-in `GITHUB_TOKEN` for GitHub Container Registry and the repository's `DOCKER_TOKEN` secret for Docker Hub. After the first GHCR publication, set the package visibility to **Public** so clusters can pull the image without credentials. [GitHub package visibility](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility#configuring-visibility-of-container-images-for-your-personal-account)

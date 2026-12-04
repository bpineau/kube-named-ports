# kube-named-ports

[![CI](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml/badge.svg)](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml)

Use Kubernetes Service annotations to manage Compute Engine named ports on a GKE cluster. The controller watches Services in every namespace and applies their declarations to each node pool's instance groups, including groups in different zones.

## Declare a named port

Annotate a Service with the name and port number that the load balancer should use to reach the backend on a node. For a NodePort Service, use the allocated `nodePort`. The controller reads the annotations independently of the Service's `port` and `targetPort`.

```yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  annotations:
    kube-named-ports.io/port-name: "web"
    kube-named-ports.io/port-value: "30080"
spec:
  type: NodePort
  selector:
    app: web
  ports:
    - port: 80
      targetPort: 8080
      nodePort: 30080
```

To declare several named ports on one Service, put a JSON object in the `port-map` annotation.

```yaml
metadata:
  annotations:
    kube-named-ports.io/port-map: '{"web":30080,"tls":30443}'
```

Port names must be lowercase RFC 1035 labels, 1 to 63 characters long. Port numbers must be between 1 and 65535. Each name can appear only once in the JSON object. If a Service declares the same name in both formats, the `port-name` and `port-value` pair takes precedence. [Compute Engine named port fields](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts)

The controller logs invalid declarations and skips the affected Service. If two Services assign different numbers to the same name, the controller logs the conflict and continues to manage the other names.

A declaration replaces all port numbers for that name on each instance group. Other names keep all of their existing port numbers. Removing an annotation or deleting a Service leaves the last value in Compute Engine and stops the controller from managing it, unless another Service still declares the name. Anyone who can annotate a Service can therefore change load balancer backends across the cluster. [Multiple port numbers for a named port](https://docs.cloud.google.com/compute/docs/instance-groups/adding-an-instance-group-to-a-load-balancer#multiple_port_numbers_for_a_named_port)

## Run locally

Build with Go 1.27. To preview changes, select a Kubernetes context for the target cluster and configure Google Application Default Credentials. Pass `--dry-run` to see which instance groups the controller would update. [Application Default Credentials](https://docs.cloud.google.com/docs/authentication/application-default-credentials)

```sh
make build
./kube-named-ports --cluster=example --project=example-project --location=us-central1 --dry-run
```

Set `--location` to the region or zone of the GKE control plane. The `--zone` flag is an alias. If you omit the location, the controller searches the project for a cluster with that name. If several clusters match, specify the location. On GKE, the controller can read the project ID from the metadata server. For Kubernetes credentials, it uses the standard kubeconfig loading rules, including `KUBECONFIG`. [GKE cluster discovery](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters/list)

Changes to Service declarations trigger reconciliation. As long as at least one named port is active, the controller also checks for new node pools and changes in Compute Engine every 900 seconds by default. Set `--resync-interval=0` to disable periodic checks. The controller retries API errors with backoff.

Before each write, the controller rechecks the declarations in its Service cache and includes the instance group's fingerprint in the request. This lets Compute Engine reject concurrent updates made with an outdated fingerprint. The controller then waits for the zonal operation to finish. [GKE node pool instance groups](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools) · [Compute Engine fingerprints](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts) · [Zonal operations](https://docs.cloud.google.com/compute/docs/reference/rest/v1/zoneOperations/wait)

## Configuration

Run `kube-named-ports --help` for the full list of flags. Command-line flags take precedence over `KMP_` environment variables, which take precedence over the configuration file and built-in defaults. This order also applies when you use `zone` in one place and `location` in another. The controller validates the effective value of each boolean and integer option.

For example, set `KMP_RESYNC_INTERVAL=60` to check every minute or `KMP_LOG_DOT_LEVEL=info` to log at the info level. Use `--config=path.yaml` to select a configuration file. Without that flag, the controller looks for a configuration file named `kube-named-ports` with a supported extension, such as `.yaml`, in `/etc/knp`, `/etc/kmp`, your home directory, then the working directory. If you specify a file, the controller must be able to read it.

## Deploy on GKE

In the example Deployment, replace `kube-named-ports:local` with an image the cluster can pull and set `--cluster` to your cluster's name. You can also build the Dockerfile from this checkout and push the image to your own registry. [Deployment manifest](deploy/controller.yaml)

The manifest creates a ServiceAccount and grants it permission to watch Services and participate in leader election using a Kubernetes Lease. The liveness probe uses `/health`. The readiness probe uses `/readyz` and succeeds once the Service cache has synchronized. To expose Prometheus metrics, set `--metrics-bind-address`.

Enable the Kubernetes Engine and Compute Engine APIs. Use Workload Identity Federation for GKE to grant the Deployment's ServiceAccount access to the target project. The controller uses the following Google Cloud permissions. [Authenticate GKE workloads](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)

| Permission | Purpose |
| --- | --- |
| `container.clusters.list` | Find the cluster when `--location` is omitted |
| `container.clusters.get` | List the cluster's node pools |
| `compute.instanceGroupManagers.get` | Find the instance group behind each managed instance group |
| `compute.instanceGroups.get` | Read the group's named ports and fingerprint |
| `compute.instanceGroups.update` | Update the group's named ports |
| `compute.zoneOperations.get` | Wait for the update to finish |

Dry runs require only the permissions for discovery and reads. [List node pools](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools/list) · [Get an instance group manager](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroupManagers/get) · [Get an instance group](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/get)

## Development and releases

```sh
make test      # Run unit and Google API contract tests with the race detector
make envtest   # Test Service watches and leader failover with a local Kubernetes API server
make lint      # Run golangci-lint v2
docker build -t kube-named-ports:local .
```

To test the release locally, run `goreleaser release --snapshot` with Docker running. GoReleaser creates Linux and macOS archives for amd64 and arm64, writes SHA-256 checksums to `dist/`, and loads both Linux images into Docker. For example, on an arm64 machine, run `docker run --rm bpineau/kube-named-ports:snapshot-arm64 version`.

Pushing a version tag such as `v1.2.3` runs the tests on the tagged commit, then publishes the archives and checksums to GitHub Releases and a multi-platform image to Docker Hub. Stable releases also update the `latest` image tag. A tag such as `v1.2.3-rc.1` publishes a GitHub prerelease and an image tagged with that version. The release workflow uses the repository's `DOCKER_TOKEN` secret for Docker Hub. [GitHub Releases](https://github.com/bpineau/kube-named-ports/releases) · [Docker Hub](https://hub.docker.com/r/bpineau/kube-named-ports)

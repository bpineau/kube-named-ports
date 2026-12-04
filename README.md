# kube-named-ports

[![CI](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml/badge.svg)](https://github.com/bpineau/kube-named-ports/actions/workflows/ci.yml)

Declare Compute Engine named ports on a GKE cluster's node pools with Kubernetes Service annotations. The controller watches Services across all namespaces and reconciles each backing instance group, including groups in different zones of a regional cluster.

## Declare a port

Set the port number that the backend serves on the node. For a NodePort Service, use its allocated NodePort. The annotations are explicit and independent of the Service's `port` and `targetPort`.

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

To declare several names on one Service, use a JSON object in a string annotation.

```yaml
metadata:
  annotations:
    kube-named-ports.io/port-map: '{"web":30080,"tls":30443}'
```

Names must be lowercase RFC 1035 labels of 1 to 63 characters. Port numbers range from 1 to 65535. Each name may appear only once in a JSON port map. If both annotation formats specify the same name on one Service, the explicit name/value pair takes precedence. An invalid declaration skips that Service and produces a log entry. When different Services declare different numbers for the same name, the controller logs the conflict and continues with the other names. [Compute named port fields](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts)

A declared name owns all of its port numbers on each group. Other names retain all their existing numbers, including names with several ports. Removing an annotation or deleting a Service releases its declaration. Ports already in Compute stay in place until explicitly changed. Service writers can affect cluster-wide load balancer backends through these annotations. [Named ports and load balancing](https://docs.cloud.google.com/compute/docs/instance-groups/adding-an-instance-group-to-a-load-balancer#multiple_port_numbers_for_a_named_port)

## Run

Build with Go 1.27. Start with a read-only preview using the Kubernetes context and Google Application Default Credentials for the target cluster.

```sh
make build
./kube-named-ports --cluster=example --project=example-project --location=us-central1 --dry-run
```

Set `--location` to the control plane's region or zone. The existing `--zone` flag is an alias. With no location, the controller looks across all locations in the project for a unique match. In GKE, the project can be read from the metadata server. Local runs use standard kubeconfig loading, including `KUBECONFIG`. [GKE cluster discovery](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters/list) · [Application Default Credentials](https://docs.cloud.google.com/docs/authentication/application-default-credentials)

Service changes trigger reconciliation immediately. The controller also checks for cloud-side drift and new node pools every 900 seconds while it has active declarations. `--resync-interval=0` disables the periodic check. API errors are retried with backoff. Before writing a group, the controller rechecks the declarations in the Service cache. Each write includes the group's current fingerprint and waits for the zonal operation to finish. [Node pool instance groups](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools) · [Compute optimistic locking](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/setNamedPorts) · [Zonal operations](https://docs.cloud.google.com/compute/docs/reference/rest/v1/zoneOperations/wait)

Use `--help` for all flags. Configuration precedence is flags, then `KMP_` environment variables, then the configuration file, then defaults. This applies across the `zone` and `location` aliases. Boolean and integer settings must be valid at the selected precedence. For example, `KMP_RESYNC_INTERVAL=60` sets the interval and `KMP_LOG_DOT_LEVEL=info` sets the log level. Use `--config=path.yaml` to select a file. The default search looks for `kube-named-ports.yaml` in `/etc/knp`, `/etc/kmp`, the home directory and the working directory. An explicitly requested file must be readable.

## Deploy on GKE

Build the image from this checkout, push it to a registry accessible to the cluster, and set that image and the target cluster in the example manifest. The manifest includes a ServiceAccount, RBAC, a Deployment with Lease leader election, and HTTP probes. Liveness uses `/health`. Readiness uses `/readyz` and checks that the Service cache has synchronized. Prometheus metrics are opt-in through `--metrics-bind-address`. [Deployment manifest](deploy/controller.yaml)

Use Workload Identity Federation for GKE to grant the Deployment's Kubernetes ServiceAccount access to the target project. Enable the Kubernetes Engine and Compute Engine APIs. The Google identity needs the following permissions. [Authenticate GKE workloads](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)

| Google Cloud permission | Used for |
| --- | --- |
| `container.clusters.list` | Discover the cluster when `--location` is omitted |
| `container.clusters.get` | List the target cluster's node pools |
| `compute.instanceGroupManagers.get` | Resolve a managed instance group's backing resource |
| `compute.instanceGroups.get` | Read current named ports and their fingerprint |
| `compute.instanceGroups.update` | Apply an update |
| `compute.zoneOperations.get` | Wait for that update to complete |

Dry runs need only the discovery and read permissions. [GKE node pool listing](https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters.nodePools/list) · [Instance group managers](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroupManagers/get) · [Instance groups](https://docs.cloud.google.com/compute/docs/reference/rest/v1/instanceGroups/get)

## Development

```sh
make test      # Unit and Google HTTP contract tests, with the race detector
make envtest   # Downloads etcd and kube-apiserver and tests the Service watch
make lint      # Requires golangci-lint v2
docker build -t kube-named-ports:local .
```

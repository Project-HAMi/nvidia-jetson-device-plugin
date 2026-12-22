# 0.5 Image builds and Helm deployment

**English** | [简体中文](0_5_image-and-helm_cn.md)

Parent [0 Goals and scope](0_goal.md) · [Deployment acceptance tests](0_4_validation.md#image-and-helm-deployment-acceptance-tests)

**Implemented and tested.** See the [repository README](../../README.md) for build and installation commands and the [chart README](../../charts/jetson-gpumem/README.md) for node prerequisites and configuration.

## Deliverables and scope

The target is Jetson Orin nodes running Linux arm64 and Kubernetes v1.28. A single Helm 3 installation deploys all project components. Administrators do not need to preinstall the Manager or Hook or configure systemd services.

| Deliverable | Entry point | Responsibilities |
| --- | --- | --- |
| Shared image | Root `Dockerfile`, `.dockerignore` and Makefile | Contains `jetson-gpumem`, `libcuda-quota.so` and installation logic. Startup arguments select the plugin, Manager or Hook installer. |
| Helm chart | `charts/jetson-gpumem/` | Provides `Chart.yaml`, `values.yaml`, `values.schema.json`, templates and documentation. Manages two DaemonSets, their respective ServiceAccounts and RBAC. |

Both DaemonSet templates and the Manager init container in a release must reference exactly the same image. The chart resolves the repository and tag once for all components. It provides no per-component image overrides. Never reuse release tags. Check actual image digests during deployment.

The repository README provides the shortest path from building the image to running a workload Pod. The chart documentation lists all parameters, node preflight checks, upgrade and rollback procedures and common errors. The shared image is unsuitable for CUDA workloads.

## Building and publishing images

Run the commands from the repository root. The registry, tag and capacity below are examples.

```sh
export IMAGE_REPOSITORY=registry.example.com/jetson/jetson-gpumem
export IMAGE_TAG=dev-$(git rev-parse --short HEAD)
make image IMAGE="$IMAGE_REPOSITORY:$IMAGE_TAG"
make image-push IMAGE="$IMAGE_REPOSITORY:$IMAGE_TAG"
```

- `make image` uses a multistage Docker Buildx build targeting `linux/arm64` and loads the tagged single-platform image locally. It supports native arm64 builds and building arm64 artifacts on amd64 hosts. Build stages supply the toolchain and matching CUDA development headers. No local `bin/`, GPU, CUDA SDK or cluster is required.
- Build `./cmd/jetson-gpumem` using `go.mod` and `go.sum`. Compile `hook/quota.cpp` with the production settings from `make hook`. Check that both artifacts target arm64 and are compatible with the shared libraries in the target runtime.
- The runtime image uses `ENTRYPOINT ["/usr/local/bin/jetson-gpumem"]` and defaults to `CMD ["plugin"]`. The chart passes `plugin` or `manager` to the main containers. The Manager init container runs `install-hook` once per Pod startup.
- Restrict the build context to exclude local configuration, credentials, test output and development artifacts. Keep kubeconfig, compiler toolchains, CUDA drivers and the MPS daemon out of the runtime image. Record the source revision and image version.
- `make image-push` explicitly pushes the specified image using the build host's registry login configuration. A regular build never pushes. Record the image digest, chart version and matching Manager and Hook versions in the release notes. Package the chart independently with `helm package charts/jetson-gpumem`.

## Internal builds and proxies

`make image` accepts build settings through environment variables and Make command-line assignments. Explicit command-line assignments take precedence for the same variable. Pass only configured values so the build environment and Go toolchain retain their defaults when unset. `make image-push` pushes the existing image without rebuilding it. The README includes examples for ordinary builds, internal builds and authentication.

| Build setting | Scope |
| --- | --- |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY` | Pass to build steps requiring network access through [Docker's predefined proxy arguments](https://docs.docker.com/build/building/variables/#proxy-arguments). Lowercase forms are supported. If both cases are set and conflict, use the uppercase value consistently. |
| `GOPROXY`, `GOSUMDB` | Apply only during dependency download and compilation in the Go build stage. Preserve proxy lists, separators and fallback policies exactly. Never automatically append public sources or `direct` or disable verification. |
| `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB` | Pass private module patterns according to [Go module configuration](https://go.dev/ref/mod#private-modules), preserving wildcards. If private modules must also go through the internal proxy, explicitly set `GONOPROXY=none` to prevent direct source access through inherited `GOPRIVATE` settings. |
| `GO_BUILD_IMAGE`, `HOOK_BUILD_IMAGE`, `RUNTIME_IMAGE` | Set separate Go build, CUDA Hook build and runtime base images from internal registries. If the build also needs system packages, support internal base images with preinstalled dependencies or configurable internal package sources. |

The example assumes that the internal Go proxy provides all required dependencies and forwards checksum database requests, and that the builder's configured image sources provide the base images. Replace the example hostnames with addresses reachable from the build containers.

```sh
export HTTP_PROXY=http://proxy.corp.example:3128
export HTTPS_PROXY="$HTTP_PROXY"
export NO_PROXY=localhost,127.0.0.1,goproxy.corp.example,registry.corp.example
export GOPROXY=https://goproxy.corp.example
export GONOPROXY=none
make image IMAGE=registry.corp.example/jetson/jetson-gpumem:dev
```

The BuildKit builder or Docker service connects to the registry to pull base images and push the final image. Configure network proxies, registry mirrors, trusted CAs and registry authentication separately for those services. Build-step proxy arguments do not govern these connections. Internal builds still need access to dependency sources. Fully offline builds are not guaranteed.

Use proxy and module source settings only during builds. Keep them out of the final image environment, labels and Helm values. Pass only credential-free addresses as ordinary arguments. Temporarily mount sensitive values such as authenticated proxy settings and private module credentials as [BuildKit secrets](https://docs.docker.com/build/building/secrets/). Read them only in steps that need them. Never write them to ordinary Dockerfile ARG or ENV directives, build logs, image layers, cache artifacts or release metadata.

## Node preparation

1. Verify that each node has a validated JetPack version, legacy MPS, containerd, the NVIDIA RuntimeClass and the device permissions required by workload containers. Prepare controlled workload images according to the [container injection rules](0_1_2_container-allocation.md#container-injection).
2. Verify that the node can provide the Manager container with matching legacy MPS control and server binaries, shared libraries and GPU devices. Check the CRI and PodResources socket paths, MPS user and device groups. The chart documentation must list the RuntimeClass, mounts and permissions tested on the target board. Never run a second Manager for the same GPU.
3. Check the kubelet plugin directory, existing GPU allocation policy and available system memory. Select a positive integer budget in MiB. Apply the target group label only after preflight checks pass. An arm64 architecture alone does not establish node readiness.

## Chart configuration

Each Helm release uses a fixed GPU memory budget per node. Use separate node groups and releases for different budgets. Node selections must never overlap. The first release excludes automatic capacity detection, percentage-based conversion and live updates.

| Values key | Default or requirement | Purpose |
| --- | --- | --- |
| `image.repository` | Required, nonempty | Image repository and name without a tag. |
| `image.tag` | Defaults to the chart's `appVersion` | An explicit tag takes precedence. Match it to the published build. |
| `image.pullPolicy`, `imagePullSecrets` | `IfNotPresent`, `[]` | Support private registries by referencing an existing Secret in the installation namespace. |
| `gpumem.capacityMiB` | Required positive integer, no default budget | Pass a decimal integer to `--gpumem-capacity-mib`. Each matching node advertises this amount independently. |
| `gpumem.resourceName` | `jetson.nvidia.com/gpumem` | Maps to `--resource-name` and follows the [resource configuration](0_1_device-plugin.md#resource-configuration) validation rules. |
| `nodeSelector` | Defaults to `jetson.nvidia.com/gpumem-group: default` | A nonempty group name is required. Linux and arm64 are mandatory. |
| `tolerations`, `resources` | `[]`, `{}` | Both DaemonSets share tolerations and node selection criteria. Set CPU and memory separately in `resources.plugin` and `resources.manager`. Include MPS child processes in the Manager budget. Neither component requests gpumem. |
| `paths.devicePluginDir` | `/var/lib/kubelet/device-plugins` | Pass `kubelet.sock` and `jetson-gpumem.sock` in this directory to `--kubelet-socket` and `--plugin-socket` respectively. |
| `paths.managerDir` | `/run/jetson-gpumem` | Pass `manager.sock` in this directory to `--manager-socket`. |
| `paths.hookLibrary` | `/opt/jetson-gpumem/libcuda-quota.so` | Pass to `--hook-library`. Use the same absolute host path as the Manager. |
| `manager.mpsUID`, `manager.mpsGID`, `manager.mpsMaxServers` | `1000`, `1000`, `0` | See [server configuration](0_2_mps-server.md#server-configuration). A value of 0 leaves the instance count unlimited. |
| `paths.stateDir`, `paths.pipeRoot`, `paths.logRoot` | `/var/lib/jetson-mps`, `/run/jetson-mps`, `/var/log/jetson-mps` | Directories for leases and ledgers, MPS pipes and logs respectively. |
| `paths.criSocket`, `paths.podResourcesSocket` | `/run/containerd/containerd.sock`, `/var/lib/kubelet/pod-resources/kubelet.sock` | Runtime reconciliation by the Manager. |
| `paths.mpsControl` | `/usr/bin/nvidia-cuda-mps-control` | Legacy MPS control executable inside the Manager container. |

Use the schema and templates to reject a missing repository, missing or invalid capacity, an empty node group or invalid paths at render time. Reject strings, `128Mi`, zero, negative values and fractions for capacity. Paths must be absolute. A mount directory cannot be the filesystem root. Error messages must identify the configuration key.

## DaemonSets and permissions

The two DaemonSets use identical node selection criteria and different Pod selectors. Each matching node runs one plugin Pod and one Manager Pod. Both use the Downward API to populate `NODE_NAME` from `spec.nodeName` and use their own in-cluster credentials. ClusterRole and binding names distinguish the release, namespace and component. The Pods can start in either order.

### Device Plugin

- Use `RollingUpdate` with `maxUnavailable: 1` and `maxSurge: 0`. As specified in [Pod informer](0_1_device-plugin.md#pod-informer), grant only `list` and `watch` on `pods` across all namespaces.
- Mount the kubelet plugin directory read-write and the directory containing the Manager socket read-only so the plugin can observe socket recreation. Return only the Hook's host path to the kubelet. The plugin needs no mounts for the Hook, ledger, CRI or PodResources.
- Use UID 0 to connect to the Manager's `0600` socket. Disable privileged mode and privilege escalation, drop all capabilities and use a read-only root filesystem. Leave hostPID and hostNetwork disabled.

### Manager

- Use `OnDelete` and manage the MPS daemon and server for each lease directly. Grant only `get` on `pods` across all namespaces. Use hostPID to check host PIDs, start times and cgroups and to verify that MPS client PIDs match runtime records.
- Use dedicated read-write hostPath mounts for the Manager socket directory, state, pipes and logs. Deployment creates project-owned directories. Shared directories must support either Pod starting first. Node paths must match those passed to the kubelet. Mount the directories required for CRI and PodResources with narrowly scoped access. Never mount the host root directory.
- Supply legacy MPS tools and dependencies through the node's NVIDIA container environment and necessary read-only mounts. Ensure that the Manager can switch UID/GID as configured and that MPS child processes can access devices. Report specific errors when tools, the Hook or runtime dependencies are unavailable. Never confirm an invalid allocation.

## Hook installation

The Manager Pod's init container reads `libcuda-quota.so` from a separate directory in the image. It mounts the dedicated parent directory of `paths.hookLibrary` as a writable hostPath at `/host/hook` and uses the configured filename as the installation target. It mounts the ledger state directory at `/host/state`. Both mounts are separate from the Hook source path in the image. If the target contents already match, return success immediately. Otherwise, write a temporary file in the same directory, verify its contents and access permissions and rename it atomically. The main container mounts the Hook directory read-only. Installation failure must prevent Manager startup. Workload containers continue loading the Hook according to the [container injection rules](0_1_2_container-allocation.md#container-injection).

Update the Manager and Hook together. Perform the initial installation on an empty node. If unexpected recreation encounters old leases and the Hook needs replacement, preserve the old file and block replacement. First restore matching versions to complete reconciliation and drain the node.

## Installation and operations

The example reuses the environment variables from the build. Replace the node name and the 4096 MiB budget to suit the deployment.

```sh
kubectl label node jetson-orin jetson.nvidia.com/gpumem-group=default
helm upgrade --install jetson-gpumem ./charts/jetson-gpumem \
  --namespace jetson-system --create-namespace \
  --set-string image.repository="$IMAGE_REPOSITORY" \
  --set-string image.tag="$IMAGE_TAG" \
  --set gpumem.capacityMiB=4096
kubectl -n jetson-system get daemonsets,pods -o wide
kubectl describe node jetson-orin
```

An empty node should advertise 4096 resource units. Request the integer `128` in a configured workload Pod to verify a 128 MiB allocation. See [extended resources and Quantity](0_1_1_gpu-memory-resource.md).

## Taking a node offline and draining it

Before any planned Manager restart, upgrade, rollback, configuration change, migration or removal, operators must take affected nodes offline and drain all workloads. Essential system Pods and this project's management Pods may remain. Prevent new workloads from starting throughout maintenance, including already bound Pods, container restarts and workloads that bypass normal scheduling. Running `cordon` alone or counting only GPU Pods is insufficient to establish a complete drain.

Verify that there are no pending, running or terminating workload Pods, residual workload containers, CUDA clients or in-flight allocations. Wait for the original Manager to finish cleanup under the [lease reclamation criteria](0_2_1_server-lifecycle.md#lease-reconciliation-and-reclamation). Confirm that no leases or MPS instances remain. If verification is impossible, pause the planned operation. Operators are responsible for draining. The first release adds no maintenance mode, status API or automatic Helm drain job.

## Upgrades and rollbacks

1. Review the rendered diff before upgrading. Changes limited to compatible plugin arguments can roll out independently. Changing the shared image updates both templates. The plugin rolls automatically, while old Manager Pods remain until deleted or unexpectedly recreated. `OnDelete` cannot prevent replacement caused by eviction, node failure or changes in selection criteria.
2. Node-by-node upgrades require compatible interfaces, paths, permissions and resource mappings across old and new versions of the plugin and Manager. Take the first maintenance node offline and drain it before running `helm upgrade`. After draining each node, delete only that node's old Manager Pod. The new Pod installs the matching Hook. If versions are incompatible or changes affect budgets, resource names, node selection or shared paths, drain all affected nodes before modifying the release.
3. On each node, verify both actual image digests, Hook contents, Manager reconciliation results, sockets, plugin registration and resource counts. Resume workload scheduling only after the node passes health checks. A successful Helm operation cannot replace per-node verification.
4. Rollbacks follow the same drain and compatibility requirements. After `helm rollback`, replace the affected Manager Pods one node at a time and verify that the matching Hook has also been restored.

## Uninstallation

Drain all target nodes in the release and verify that lease reclamation is complete before running `helm uninstall jetson-gpumem -n jetson-system`. Check resource removal and manually applied labels. The chart does not recursively remove host Hook, state or log directories. Operators handle residual files after confirming that nothing references them.

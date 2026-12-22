# Helm chart for Jetson GPU memory quotas

**English** | [简体中文](README_cn.md)

Use Helm 3 with Kubernetes v1.28 on prepared Linux arm64 Jetson Orin nodes. Each release selects one node group and sets a fixed budget in MiB per node. Releases must select disjoint groups.

## Node preflight checks

- Verify JetPack 6.2, L4T 36.4.3, CUDA 12.6 and legacy MPS. The CRI and PodResources sockets must be accessible. The NVIDIA RuntimeClass (default `nvidia`) must inject the GPU devices and matching CUDA driver libraries. The Manager mounts `nvidia-cuda-mps-control`, `nvidia-cuda-mps-server`, `/etc/passwd` and `/etc/group` read-only from the host. It also mounts the single device tree file `/sys/firmware/devicetree/base/compatible` read-only to identify Tegra when the OCI runtime masks `/sys/firmware`.
- The Manager needs hostPID and a limited set of Linux capabilities to inspect host processes, switch to the MPS user and access local ledgers. Admission policies in the target namespace must allow these capabilities, hostPID and the required hostPath volumes. The plugin runs in a separate Pod with only the writable device plugin directory and the read-only Manager socket directory. Both containers run as UID 0. Only the owner can connect to the Manager socket.
- Verify the host account and supplementary groups for the MPS UID/GID. The test board uses `1000:1000`, video GID 44 and render GID 104. Configure workload containers with the same host identity and the actual device groups on the node. Before labeling a node, check that no other Manager is running and no other plugin registers the same resource.
- Choose a whole number of MiB, allowing headroom for drivers, system memory and workloads. Use a dedicated parent directory for the Hook library and dedicated node directories for the Manager socket, leases, pipes and logs. Paths must match the host paths visible to the container runtime.

## Values

| Key | Default | Description |
| --- | --- | --- |
| `image.repository` | Required | Repository and name of the shared image. |
| `image.tag` | Chart `appVersion` | Use an immutable release tag. |
| `image.pullPolicy` | `IfNotPresent` | All three containers use the same image and pull policy. |
| `imagePullSecrets` | `[]` | Registry Secrets in the release namespace. Each entry takes the form `{name: registry-secret}`. |
| `gpumem.capacityMiB` | Required positive integer | Budget in MiB for each matching node. |
| `gpumem.resourceName` | `jetson.nvidia.com/gpumem` | Extended resource name registered on the node. |
| `nodeSelector` | `jetson.nvidia.com/gpumem-group: default` | The group name must be nonempty. The chart also requires Linux and arm64. |
| `tolerations` | `[]` | Shared by both DaemonSets. |
| `resources.plugin`, `resources.manager` | `{}` | CPU and memory requests and limits. Include MPS child processes in the Manager budget. |
| `manager.mpsUID`, `manager.mpsGID` | `1000`, `1000` | Host UID and GID for MPS. |
| `manager.mpsMaxServers` | `0` | Maximum instance count. Zero disables this additional limit. |
| `manager.runtimeClassName` | `nvidia` | RuntimeClass that provides GPU devices and driver libraries to the Manager. |
| `paths.devicePluginDir` | `/var/lib/kubelet/device-plugins` | Kubelet device plugin directory. |
| `paths.managerDir` | `/run/jetson-gpumem` | Manager socket directory shared by both DaemonSets. |
| `paths.hookLibrary` | `/opt/jetson-gpumem/libcuda-quota.so` | Absolute host path to the Hook. The chart mounts its dedicated parent directory. |
| `paths.stateDir` | `/var/lib/jetson-mps` | Shared ledgers and lease state. |
| `paths.pipeRoot` | `/run/jetson-mps` | MPS pipe root. Leave room in the Unix socket path for the lease generation and filename. |
| `paths.logRoot` | `/var/log/jetson-mps` | Root for per-instance MPS logs. |
| `paths.criSocket` | `/run/containerd/containerd.sock` | containerd CRI socket. Mounting the directory makes socket replacements visible. |
| `paths.podResourcesSocket` | `/var/lib/kubelet/pod-resources/kubelet.sock` | PodResources socket. The chart mounts its parent directory. |
| `paths.mpsControl` | `/usr/bin/nvidia-cuda-mps-control` | Host control utility mounted at the same absolute path in the Manager. |
| `paths.mpsServer` | `/usr/bin/nvidia-cuda-mps-server` | Legacy MPS server on the host, mounted at the standard location in the Manager. |

## Render and install

```sh
helm lint charts/jetson-gpumem --strict \
  --set-string image.repository=registry.example.com/jetson/jetson-gpumem \
  --set gpumem.capacityMiB=4096
helm package charts/jetson-gpumem
```

Follow the [installation instructions](../../README.md#install-and-test-a-workload-pod). Check that each DaemonSet creates one Pod on each target node. The Manager init container reads the Hook from the shared image and uses fixed mounts at `/host/hook` and `/host/state` to install it on the host and check leases. The main container uses the configured host paths. Check node Capacity and Allocatable, then run a CUDA Pod to verify allocation and release.

## Upgrades, rollbacks and removal

1. Review changes to the rendered manifests. The plugin uses RollingUpdate with at most one unavailable Pod and no surge. Compatible plugin-only parameter changes can roll out independently. The Manager uses OnDelete, so existing Pods keep running until deleted or unexpectedly recreated. All three entrypoints share one image configuration.
2. Before replacing a Manager, take the node out of service, drain all workloads and prevent new starts. Verify that old containers and CUDA clients have exited and the original Manager has reclaimed all leases and servers. For any change to the budget, resource name, node selection or shared paths, or for incompatible component versions, drain all affected nodes before applying Helm changes.
3. Run `helm upgrade` or `helm rollback`, then delete the Manager Pods that need replacement one node at a time. Check the actual image digests of both main containers and the init container, Hook contents, sockets, lease reconciliation and reported capacity. Verify with a CUDA workload before resuming scheduling.
4. Drain all target nodes and wait for cleanup before uninstalling. Run `helm uninstall jetson-gpumem -n jetson-system`, then check DaemonSets, RBAC and node resource reporting. Remove group labels as needed. The Hook, lease state directory and logs remain on the host. Operators can remove them after confirming that nothing references them.

See the [maintenance and recovery specification](../../docs/spec/0_5_image-and-helm.md#upgrades-and-rollbacks).

## Troubleshooting

- **Invalid image, capacity or path during rendering.** Supply a repository and a positive integer `capacityMiB`, for example `--set gpumem.capacityMiB=4096`. Check the node selector and mount paths against the table.
- **Hook installation fails.** Check the host destination directory and the arm64 Hook in the image. If old leases block a different Hook version, restore the matching image, reconcile the leases and drain the node first.
- **Missing MPS tools, libraries or devices.** Check the RuntimeClass, host executables, driver injection and host UID/GID. Manager logs identify the failing tool or socket.
- **Missing Manager socket or allocation failure.** Check both DaemonSets' node selectors, the shared socket path and Manager logs. The Pods can start in either order. Retry allocation after the Manager recovers.
- **Unexpected Manager exit.** Existing CUDA clients may lose their MPS server. Take the node out of service, reconcile and terminate old workloads and leases, then resume allocations.

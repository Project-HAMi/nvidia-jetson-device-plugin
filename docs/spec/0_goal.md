# 0 GPU memory quotas on Jetson Orin

**English** | [简体中文](0_goal_cn.md)

Status **Draft for review**

Date **2026-12-17 (Beijing time)**

## Contents

- [0.1 Device Plugin](0_1_device-plugin.md)
  - [0.1.1 Extended resources and Quantity](0_1_1_gpu-memory-resource.md)
  - [0.1.2 Allocate, PreStart and container injection](0_1_2_container-allocation.md)
- [0.2 MPS Server](0_2_mps-server.md)
  - [0.2.1 Server leases, lifecycle and cleanup](0_2_1_server-lifecycle.md)
- [0.3 CUDA Hook](0_3_cuda-hook.md)
  - [0.3.1 Switching between MPS and Hook enforcement](0_3_1_quota-switching.md)
  - [0.3.2 CUDA memory accounting and its limits](0_3_2_memory-accounting.md)
- [0.4 Acceptance criteria and test results](0_4_validation.md)
- [0.5 Image builds and Helm deployment](0_5_image-and-helm.md)

## Goals and scope of the first release

**The first release provides application-level CUDA memory quotas.** In a controlled workload image, all CUDA processes in a container share one quota. The Hook charges bytes requested through supported CUDA APIs synchronously. It adds verified overhead from sampled MPS usage when it can attribute that usage without double counting. Sampling introduces a delay. This release provides no driver-level guarantee of physical memory isolation.

On Kubernetes v1.28, the plugin registers `jetson.nvidia.com/gpumem` for Jetson Orin. One unit defaults to 1 MiB. Each workload container with an allocation gets its own legacy MPS server. **MPS enforces a verified limit per CUDA client process. The CUDA Hook maintains a shared ledger and enforces the aggregate container limit on supported allocation paths.** The plugin injects the Hook through `LD_PRELOAD`. The Hook has no NVML dependency.

The Device Plugin builds a response for each container request from the kubelet. For new allocations the node Manager creates the server, Hook configuration, socket and ledger. It retains committed resources. Node startup and plugin registration only recover existing allocations.

The first release supports workload containers requesting memory in `spec.containers`. Separate quotas and lease lifecycles for `spec.initContainers` are out of scope.

Support depends on the workload image and the CUDA APIs tested. The Hook charges verified context overhead, kernel local memory and pool reservations under the [MPS calibration and deduplication rules](0_3_2_memory-accounting.md#mps-calibration-and-deduplication). See [memory accounting](0_3_2_memory-accounting.md) for limits on deduplicating shared backing memory across processes and on pool reuse. Jetson's CPU and integrated GPU share DRAM. Leave room in the node budget for drivers, MPS, framework caches and host processes.

The Hook tracks individual allocations. A free matches only the live allocation at that address. Asynchronous frees require evidence of completion in the relevant context and synchronization scope. If CUDA has freed the memory but the ledger update fails, the charge remains pending and retries independently. The old allocation no longer participates in address matching. See [allocation identity and refunds](0_3_2_memory-accounting.md#asynchronous-frees-and-address-reuse).

The test platform is a Jetson Orin NX running JetPack 6.2, L4T 36.4.3, CUDA 12.6 and legacy MPS 12060. Two daemon/server pairs shared the same GPU, each serving a separate unprivileged Docker container. Multiprocess Hook tests covered direct CUDA and legacy MPS, the Driver API and the Runtime API with statically and dynamically linked cudart. Single-node Kubernetes v1.28 regression tests covered basic quotas, process slot reclamation, ONNX Runtime CUDA inference and health reporting for quarantined leases. Combined failure recovery and production release checks remain open. See [0.4 Acceptance criteria and test results](0_4_validation.md).

## Future work on physical memory isolation

A separate project will evaluate a hard per-container limit enforced by the driver. This release targets application-level quotas. Future work covers CUDA allocations that bypass the Hook, actual pool reservations and shared backing memory. The current Orin cgroup v2 environment lacks `dmem`. The NVIDIA `misc` backend and hard-limit interface still need validation on the target platform. See [future isolation tests](0_4_validation.md#future-acceptance-tests-for-hard-physical-memory-isolation), [NVIDIA cgroup memory partitioning](https://docs.nvidia.com/deploy/mps/latest/mpsv3-memory-partitioning.html) and [CUDA for Tegra limitations](https://docs.nvidia.com/cuda/cuda-for-tegra-appnote/#cuda-features-not-supported-on-tegra).

## Component responsibilities

**Image builds and Helm deployment are implemented and have passed functional tests.** See the [deployment test results and release checklist](0_4_validation.md#image-and-helm-deployment-acceptance-tests).

One Helm chart deploys two independent DaemonSets on each selected node. The Device Plugin, Manager and CUDA Hook installer share one Linux arm64 image. The plugin supports independent rolling updates. The Manager uses `OnDelete`. Before planned maintenance, operators take the node out of service and drain all workloads. Configure [private network and proxy settings](0_5_image-and-helm.md#internal-builds-and-proxies) on the builder. See [0.5 Image builds and Helm deployment](0_5_image-and-helm.md) for node preparation and installation settings.

| Component | Responsibility |
| --- | --- |
| Device Plugin (DaemonSet) | Register `gpumem` and report health. Count the device IDs in each `ContainerAllocateRequest` to determine MiB. Ask the Manager to create a server, Hook configuration and ledger on demand. Return devices, environment variables and mounts for the kubelet to apply to that container. Forward local Pod lifecycle events through the [Pod informer](0_1_device-plugin.md#pod-informer). |
| Node Manager (DaemonSet) | Start MPS servers on demand, configure and verify the per-client limit, and manage leases, Hook configuration and ledgers. Cross-check kubelet, containerd and MPS client state to establish process ownership and calibrate usage. Reconcile leases on Pod events or missed Hook heartbeats and reclaim them after confirming release. |
| CUDA Hook (workload container) | Intercept supported CUDA Driver API calls and dynamic entry point lookups. Register processes and reserve, roll back or refund charges in the shared ledger. Each CUDA process updates its heartbeat in that ledger every 60 seconds. No NVML is required. |
| containerd/OCI integration (node) | After the kubelet applies the allocation, reconcile the configured RuntimeClass, runtime metadata and lease generation. Pod UID, container instance and host PID/cgroup become available at runtime. The Device Plugin API supplies only device IDs at allocation time. |
| Pod template or admission component | Configure the host UID/GID, device groups and RuntimeClass for controlled images. Validate Hook and MPS startup settings. |

## Open questions for review

1. **Rollout scope.** Select the nodes and controlled images eligible for application-level quotas. Document exactly what `gpumem` measures.
2. **Workload compatibility.** Check for VMM file descriptor import/export, unsupported asynchronous completion paths and pools that retain memory under high release thresholds. Define a compatibility list and memory budgets for the target workloads.
3. **Node integration and recovery.** Validate the RuntimeClass, lease identity propagation, client PID mapping and reconciliation permissions on Kubernetes v1.28 and containerd 1.7.27. Use measurements to set startup and heartbeat timeouts and an instance cap. Verify the [lease reclamation conditions](0_2_1_server-lifecycle.md#lease-reconciliation-and-reclamation).
4. **Process slots with outstanding GPU work.** On Jetson Orin NX, a client disappeared from the MPS list before a running kernel produced a completion marker. Disconnection only establishes connection state. A proposal under review would record supported kernel and CUDA Graph submissions in the shared ledger, remove protection on proof of context or stream completion, and retain slots until completion or safe termination is certain. This protection is unimplemented. See [slot reclamation and board tests](0_2_1_server-lifecycle.md#process-slot-reconciliation-and-reclamation).
5. **Production deployment.** Confirm the minimum mounts and permissions the Manager needs for legacy MPS tools, GPU devices and host processes on each target configuration. Verify separate budgets for disjoint node groups and node-by-node upgrades against the [deployment specification](0_5_image-and-helm.md).

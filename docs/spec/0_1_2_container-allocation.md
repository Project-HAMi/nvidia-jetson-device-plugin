# 0.1.2 Allocate, PreStart and container injection

**English** | [简体中文](0_1_2_container-allocation_cn.md)

Parent [0.1 Device Plugin](0_1_device-plugin.md)

## Allocation and startup checks

See [Goals and scope of the first release](0_goal.md#goals-and-scope-of-the-first-release) for eligible containers.

`ContainerAllocateRequest` provides the device IDs selected by the kubelet. It includes no Pod UID, container ID or host PID. The plugin builds one `ContainerAllocateResponse` per request and the kubelet applies it to the container. A lease identifies an allocation by resource name and normalized set of device IDs. The node tracks its generation. [Kubernetes v1.28 Device Plugin API](https://github.com/kubernetes/kubernetes/blob/v1.28.0/staging/src/k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1/api.proto)

1. **Create resources on demand.** Validate device IDs and uniqueness for each container and count them to determine MiB. For each new valid allocation, start a dedicated legacy MPS daemon/server pair, wait for readiness and set the per-client limit to `<N>M`. Verify it using the [limit readback rules](0_2_mps-server.md#node-management-and-on-demand-startup). Generate the Hook configuration and a shared ledger capped at `N × 1048576` bytes. All allocations use the same aarch64 Hook library. [Legacy NVIDIA MPS limits](https://docs.nvidia.com/deploy/mps/610/appendix-tools-and-interface-reference.html)
2. **Persist the allocation before handoff.** Save the ID set, quota, lease generation, server identity, pipe, configuration, ledger path and response before replying. Concurrent copies of an in-flight request share the creation result. Confirmed retries of the same allocation reuse its resources. IDs can be reassigned after release. If a previous lease is ambiguous, retain its resources until node reconciliation resolves it. On batch failure, roll back new uncommitted reservations from that batch.
3. **Verify by device ID.** When enabled, `PreStartContainer` uses only device IDs to check the local lease, quota, server readiness and injected files. Return a specific error on failure. The first validation target is a standard v1.28 Pod with the NVIDIA RuntimeClass. [Kubelet device management in v1.28](https://github.com/kubernetes/kubernetes/blob/v1.28.0/pkg/kubelet/cm/devicemanager/manager.go)

## Container injection

| Item | Design |
| --- | --- |
| Jetson GPU and driver libraries | Use a validated NVIDIA runtime and RuntimeClass. Check the `/dev/nvgpu/igpu0/` character device and driver libraries on the target JetPack release. Node configuration provides GPU access to the Manager. |
| MPS pipe | Mount the lease's dedicated pipe directory read-only and select the server with `CUDA_MPS_PIPE_DIRECTORY`. The node sets the MPS limit. Workloads need not set `CUDA_MPS_PINNED_DEVICE_MEM_LIMIT`. |
| Hook and ledger | Mount the aarch64 Hook library and lease configuration read-only. Inject the library through `LD_PRELOAD` and mount a separate writable ledger for each lease. The Hook writes [process heartbeats](0_3_cuda-hook.md#shared-ledger-heartbeats) to the same ledger. The image entrypoint must preserve the injected `LD_PRELOAD`. Append other libraries while retaining `$LD_PRELOAD`. Environment variables are a candidate mechanism for passing the ledger path and lease ID. Verify their visibility with the target CRI. |
| Pod identity | Standard v1.28 Pods use the default host UID mapping. On the test node use `runAsUser: 1000`, `runAsGroup: 1000` and supplementary groups `44, 104`. Run workloads unprivileged, disable privilege escalation and drop capabilities. |
| Runtime reconciliation | After the kubelet applies injection, the Manager verifies the association between a lease and the actual container using runtime metadata. This establishes MPS client ownership for calibration and cleanup. The OCI `createRuntime` hook does not guarantee cgroup readiness. Read the final cgroup at a stage verified on the target runtime. Inspect which control endpoints workloads can access through the MPS pipe. [OCI hook timing](https://github.com/opencontainers/runtime-spec/blob/main/config.md#posix-platform-hooks) |

See [0.2.1 Server leases, lifecycle and cleanup](0_2_1_server-lifecycle.md) for retention and reclamation, and [0.3.1 Switching between MPS and Hook enforcement](0_3_1_quota-switching.md) for runtime limits.

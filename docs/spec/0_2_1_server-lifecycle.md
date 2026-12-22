# 0.2.1 Server leases, lifecycle and cleanup

**English** | [简体中文](0_2_1_server-lifecycle_cn.md)

Parent [0.2 MPS Server](0_2_mps-server.md)

| State | Rule |
| --- | --- |
| Creation in progress, allocation uncommitted | A new allocation triggers creation. If creation fails or the allocation is known to be uncommitted, shut down any daemon and server that started and remove temporary directories and the ledger. If the plugin disconnects and the commit status is unclear, retain the lease until the Manager reconciles it. |
| Reserved or allocated | The Manager retains the server, pipe, quota and ledger. Running CUDA clients and the ledger remain usable during plugin restarts, rolling upgrades and temporary outages. |
| Client exits | The Manager follows [process slot reconciliation and reclamation](#process-slot-reconciliation-and-reclamation). Once the slot is reclaimed, the same container can continue using the lease. |
| Container released | The Device Plugin API has no release callback. The Manager cleans up once [lease reconciliation and reclamation](#lease-reconciliation-and-reclamation) confirms the original lease has ended. |
| Unknown state or server failure | Quarantine the lease, stop assigning it to new containers and mark its device IDs `Unhealthy` through [Device Plugin health reporting](0_1_device-plugin.md#registration-and-health). Preserve the original ledger and generation pending runtime reconciliation or operator action. Test MPS server crashes, Manager restarts and node restarts separately. |

Before starting a daemon, the Manager must persist its intent to start it. If the outcome of a start attempt is unknown, retain the lease, device IDs and directories and keep checking for a delayed PID file. Batch members known never to have started can be cleaned up. Before sending `quit`, verify and persist the daemon PID and start time. If the command fails or the Manager restarts, use the saved identity to check whether the original process exited. Keep the lease pending reclamation until there is evidence of exit.

## Manager maintenance and failures

Follow [taking a node offline and draining it](0_5_image-and-helm.md#taking-a-node-offline-and-draining-it) for planned operations. After the drain, the original Manager performs cleanup under the [lease reclamation criteria](#lease-reconciliation-and-reclamation). Taking a node offline alone does not prove that a particular lease has ended.

An unexpected Manager container exit, Pod eviction or node failure can destroy the corresponding server and CUDA contexts. Workload continuity is not guaranteed. On startup, the Manager reads and reconciles node state. If a server is gone or its identity is missing, quarantine the affected leases and preserve their generations and ledgers. Never create a server with the same name to let an old allocation pass PreStart. Operators take the affected node offline and recreate affected workload Pods if needed. Once the old allocation has ended and reclamation is complete, the corresponding device IDs automatically return to `Healthy`. Only then can the resources be reused.

## Quarantine and device health

The Manager distinguishes **temporary health check failures** from **lifecycle quarantine**. It passes the device IDs of unavailable leases to the [Device Plugin](0_1_device-plugin.md#registration-and-health) for reporting as `Unhealthy`.

| Scenario | Lease and device behavior | Conditions for returning to `Healthy` |
| --- | --- | --- |
| Reserved lease operating normally | Stay `Healthy`. The kubelet tracks allocated resources so capacity is not deducted twice. | Remain `Healthy` |
| Temporary health check failure | Report `Unhealthy` and revoke MPS confirmation. | The original lease identity and all health checks pass again, and the lease is free of lifecycle quarantine. |
| Server lost or identity missing | Preserve the generation, ledger and quarantine state. Reject `PreStart`. | The old allocation has ended and safe reclamation is complete. |
| Original Pod ended with MPS clients still connected | Persist the `draining` quarantine state, reject `PreStart`, defer `quit` and keep checking the runtime and clients. | All reclamation conditions are met and cleanup is complete. |
| Lease stuck in `creating` or `retiring` | Stay `Unhealthy` and prevent assignment to new containers. | Confirm the creation outcome or complete safe reclamation, then report health according to the resulting lease state. |

Startup recovery and periodic reconciliation must bound the time spent checking each lease. Distinguish a failed check from a check skipped because the round ran out of time. When the overall time budget expires, skip outstanding checks. Leases with a previously verified state retain their health status and receive priority in subsequent rounds on a rotating basis. This prevents one slow query from quarantining healthy leases. During startup recovery, mark leases with no verified state `Unhealthy` until they pass verification. Device health cannot substitute for the Hook's evidence of MPS confirmation or extend its validity.

## Process slot reconciliation and reclamation

The Manager handles process slot reuse in the shared ledger. Periodic checks, normal exit notifications from the Hook and a full slot table during registration can all trigger reconciliation. Notifications travel through the lease's own shared ledger. The Manager coalesces duplicates. Heartbeat timeouts and exit notifications only trigger a check.

A zero-balance slot can be reclaimed after the original process is verified to have exited, even if it never appeared in the MPS client list. The Manager first collects candidate records, then checks the runtime for container instances mounting the same lease ledger. On the host, it checks processes in the container's cgroup, their PIDs in the PID namespace and their start times. Container identity and the scope of process visibility must remain valid throughout the check. If reading a file in a process directory fails, the Manager may skip the process only if it independently confirms the directory has disappeared or a change in start time proves the original identity has been replaced. Any other incomplete evidence invalidates the affected reclamation attempt for that round. In the same round, the Manager must successfully fetch the corresponding server's MPS client list and confirm that no client matches the record. Retain the record if client ownership is unclear.

Before reclaiming a slot, lock the ledger and recheck the lease ledger and slot identities. Confirm that the same process has exited and that committed usage, in-flight reservations and managed memory usage are all zero. Clear the slot's MPS confirmation and calibration adjustment when reclaiming it. Retain records that may have unfinished GPU work, memory retained by a pool or cross-process references until there is sufficient evidence to release them.

Asynchronous pool and VMM IPC operations temporarily block reclamation for the duration of the call. If the call establishes a reference or its outcome cannot rule one out, keep the block. If it fails without retaining resources, remove only the temporary block for this attempt and preserve any earlier reasons for blocking reclamation. When starting a new pool or IPC operation, first convert any unexplained temporary block already in the ledger into a persistent block, then record the new attempt. New leases use a v3 ledger to track possible memory pool or cross-process references per slot. Deploy a v3-compatible Manager and Hook together. Existing v1 and v2 ledgers retain the original reclamation path for records already associated with a host PID.

The MPS client list establishes connection status. Whether a running kernel completed or was canceled requires separate verification on the target Jetson driver. In three Jetson Orin NX trials with CUDA 12.6, the test sent SIGKILL after the kernel started. The process disappeared from the MPS list after about 118 ms and the completion marker never appeared during the observation window. In the synchronized exit control, the process wrote the completion marker before disconnecting. These results cannot distinguish kernel cancellation from other internal driver termination paths. A disconnect therefore does not prove normal kernel completion or safe cleanup. A shared marker for in-flight GPU work and the rules for clearing it await design review. The on-device report is at `/home/nvidia/shouren/p01-followup.xMuIgK/report.md`.

## Lease reconciliation and reclamation

Pod termination or deletion events and Hook heartbeat timeouts trigger reconciliation by the Manager. The Manager also periodically checks outstanding leases to cover container startup failures, leases that never received a heartbeat and missed Pod events. A heartbeat timeout only triggers a check. A lease confirmed to have ended can be reclaimed even before its heartbeat times out.

After allocation, the Manager matches the resource name and device ID set against Kubernetes v1.28 PodResources `List`. It then uses containerd runtime records to verify and persist the Pod UID and container instance associated with the lease generation. The namespace, Pod name and container name from PodResources serve as lookup keys. The Pod UID and container instance distinguish a recreated Pod with the same name from a container restart within the same Pod. See [Kubernetes v1.28 PodResources](https://github.com/kubernetes/kubernetes/blob/v1.28.0/staging/src/k8s.io/kubelet/pkg/apis/podresources/v1/api.proto).

Before reclamation, the Manager must verify all of the following for the same lease generation.

1. containerd confirms that the original container instance has stopped and no container still uses the generation. For an allocation that never started, verify that no container for that generation is being created or awaiting startup.
2. The original allocation has ended and the kubelet will no longer start a container with that generation. Keep the lease if a container restart in the same Pod can still use the allocation.
3. The corresponding MPS clients have disconnected. Retain the lease if any clients remain connected or their disconnection cannot be verified.

A Pod disappearing from the API, one missing PodResources entry, a stopped heartbeat or a momentarily empty MPS client list is insufficient on its own to establish that a lease has ended. If a node data source is unavailable or ownership is uncertain, retain the generation for the next round.

Once the conditions are met, the Manager stops the daemon and server for that generation and removes the pipe, Hook configuration and shared ledger. Release the generation only after cleanup. Subsequent allocations use fresh instances and a new generation of directories.

For the durable handoff during allocation, see [0.1.2 Container allocation](0_1_2_container-allocation.md).

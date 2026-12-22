# 0.3 CUDA Hook

**English** | [简体中文](0_3_cuda-hook_cn.md)

Parent [0 Goals and scope](0_goal.md)

## Hook inside workload containers

The Hook intercepts supported CUDA Driver API calls and dynamic entry point lookups. It registers processes, reserves memory, rolls back failed requests and credits freed memory in a shared ledger. It has no NVML dependency. All processes in a container use the same ledger.

An init container in the Manager Pod installs the aarch64 Hook from the same image as the Manager. See [Hook installation](0_5_image-and-helm.md#hook-installation) for the installation path and update conditions. Workload images do not need to include the project's Hook.

The Device Plugin injects the aarch64 Hook through `LD_PRELOAD`. Accounting starts with the first request from the first process. Processes in the same container share a lease ledger. See [0.1.2 Container allocation](0_1_2_container-allocation.md) for injection settings.

## Shared ledger heartbeats

Each CUDA process writes a heartbeat immediately upon first registering in the shared ledger. A background Hook thread then updates that process's liveness record every 60 seconds. Processes in the same container share a ledger, with separate heartbeats keyed by lease generation and process identity so one process cannot mask another's exit. Use a monotonic clock to measure heartbeat age within the same node boot.

The heartbeat thread only updates liveness records and never calls CUDA. The Manager reads heartbeats and follows [lease reconciliation and reclamation](0_2_1_server-lifecycle.md#lease-reconciliation-and-reclamation) on timeout. The write interval is 60 seconds. Determine the timeout threshold during acceptance testing, allowing for normal scheduling delays.

## Process exit and slot pressure notifications

After the first successful registration, install a normal exit callback. The callback sends a best-effort notification through the current lease ledger without acquiring the ledger lock, calling CUDA or modifying the process balance. Periodic node reconciliation covers forced termination and other exits that bypass the callback.

Set a two-second deadline on a monotonic clock at entry to registration. The process-local serialization lock, initial ledger access and retries share this budget. If a new process finds no available slot, it notifies the Manager to reconcile outside the ledger lock. If registration is still incomplete at the deadline, return `CUDA_ERROR_NOT_INITIALIZED`. Operations with existing reservations continue using blocking ledger updates to ensure reliable commits, rollbacks and refunds. Registration must always succeed before the underlying allocation runs. See [process slot reconciliation and reclamation](0_2_1_server-lifecycle.md#process-slot-reconciliation-and-reclamation) for reclamation criteria.

## Further reading

- [0.3.1 Switching between MPS and Hook enforcement](0_3_1_quota-switching.md)
- [0.3.2 CUDA memory accounting and its limits](0_3_2_memory-accounting.md)

For ledger reconciliation after abnormal process exit, see [0.2.1 Server leases, lifecycle and cleanup](0_2_1_server-lifecycle.md).

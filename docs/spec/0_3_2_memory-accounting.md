# 0.3.2 CUDA memory accounting and its limits

**English** | [简体中文](0_3_2_memory-accounting_cn.md)

Parent [0.3 CUDA Hook](0_3_cuda-hook.md)

| Path | First-release behavior and evidence |
| --- | --- |
| Ordinary synchronous allocations | Reserve and refund memory for supported entry points such as `cuMemAlloc_v2` and `cuMemFree_v2`. The Hook handles dynamic Driver API lookups by the CUDA Runtime. Tests on Orin cover two processes, concurrent contention and rollback after driver allocation failure. |
| Asynchronous allocations and memory pools | Reserve the logical number of bytes requested. Continue charging after `cudaFreeAsync` is enqueued and refund logical usage according to [asynchronous frees and address reuse](#asynchronous-frees-and-address-reuse). Completion rules for events, stream destruction and graphs require separate design. Track pool `reserved` memory separately. Deduplicate retained pool memory known to be charged by MPS during calibration. Account for logical refunds and backing memory release at their respective completion points. |
| Pool retention and automatic reclamation | With the default release threshold of `0`, both default and custom pools dropped automatically from 96 MiB to 0 at stream synchronization after a free, both with direct CUDA and with MPS. At `UINT64_MAX`, 96 MiB remained after synchronization. At one point the two pools retained 192 MiB together while the Hook counted only 80 MiB. The first release reads and records pool thresholds and retained bytes without unconditionally trimming on every free. See [CUDA 12.6 memory pool attributes](https://docs.nvidia.com/cuda/archive/12.6.3/cuda-runtime-api/group__CUDART__MEMORY__POOLS.html). |
| Unshared VMM | Reserve the requested physical allocation size at `cuMemCreate`. Tests showed that releasing the handle while mappings remained kept the charge in place until the last covered mapping was removed. Partial unmaps, additional references and uncovered paths require separate acceptance tests. |
| IPC / VMM FD | Classic IPC imports across processes failed on the current board. VMM FDs support cross-process sharing but introduce duplicate charges and reference lifetime issues. First-release calibration applies to controlled images verified to be independent of this sharing path. See [VMM IPC accounting](#vmm-ipc-accounting). |
| Managed memory | Charge intercepted request bytes against the container quota as a separate Hook category. Check synchronously even with one process. On the current Orin, a client could allocate and write 160 MiB of managed memory with a legacy MPS limit of 128 MiB. Track physical residency separately. |

Application-level limits depend on controlled images and API coverage. CUDA paths that bypass the Hook do not enter the application ledger. On Tegra, clients may use direct CUDA after an MPS connection failure, so the Hook must enforce limits on covered APIs until the connection is confirmed. Hard isolation of the physical memory used by pool backing, shared backing across processes and driver overhead falls under [future physical memory isolation tests](0_4_validation.md#future-acceptance-tests-for-hard-physical-memory-isolation). See [NVIDIA MPS client connections](https://docs.nvidia.com/deploy/mps/latest/architecture.html#client-attach-detach) and [NVIDIA Tegra compute mode restrictions](https://docs.nvidia.com/deploy/mps/latest/when-to-use-mps.html#gpu-compute-modes).

## Asynchronous frees and address reuse

The Hook reuses the existing table of 4096 pointer records in each process. Each successful allocation occupies a separate entry. **An address can have at most one active record** and multiple historical records awaiting synchronization or a ledger refund. Free sequence numbers determine synchronization coverage. A sequence number of zero alone does not identify an active record.

| Record state | Condition | Accounting |
| --- | --- | --- |
| Free | `bytes == 0` | Available for the next allocation. Roll back the reservation if the underlying allocation fails. |
| Active (`Active`) | Nonempty, with no successfully submitted free | Count toward committed usage. Only this state can match a free by address. |
| Awaiting asynchronous completion (`PendingFree`) | Asynchronous free enqueued, completion unconfirmed | Keep the byte count and free sequence number. Continue charging. |
| Awaiting ledger refund (`PendingRefund`) | Synchronous free succeeded or asynchronous free completed, but the ledger has yet to be credited | Keep the original instance's byte count and accounting category. Continue charging. Only the ledger refund can be retried. |

For both synchronous and asynchronous frees, forward the underlying call and preserve its return value. If the free fails, keep the record active. On success, match only the active instance by address. After a successful synchronous free, transition to `PendingRefund` before attempting the refund. After successfully enqueuing an asynchronous free, transition to `PendingFree` and record a unique increasing free sequence number, stream, submitting thread and default stream mode. If no active record matches, preserve all historical records. A null address requires no table scan.

### Evidence that an asynchronous free has completed

Capture the current upper bound on free sequence numbers before calling the underlying synchronization operation. On success, move only `PendingFree` records in the same CUDA context with sequence numbers at or below that bound to `PendingRefund`. Stream synchronization also requires a matching stream and default stream mode. For a per-thread default stream, the submitting thread must match as well. Keep records pending if synchronization fails, does not cover them or began before the free was submitted. The Hook never initiates extra CUDA synchronization for address reuse or refund retries.

Both the allocation context and the synchronization context must be verifiable and identical. When using `cuCtxGetCurrent`, require an available entry point, a `CUDA_SUCCESS` result and a non-null context. If either context is unknown, retain `PendingFree`. Two unknown values cannot match. A later qualifying synchronization can establish completion after a failed context query at synchronization time. If the original allocation context is unknown, do not infer ownership from a later thread's current context or a reused address. Continue charging until independent evidence establishes ownership.

### Ledger refunds and retries

On entering `PendingRefund`, immediately attempt the refund using the original record. Clear the record and release the slot only after the shared ledger successfully subtracts the instance's committed usage and corresponding managed memory amount. On failure, retain this state. Never revert to `Active` or `PendingFree`. Later allocations at the same address use separate entries.

Retry each outstanding `PendingRefund` once before looking for a free slot and checking the quota on the next supported pointer allocation, and once on each subsequent successful synchronization. The allocation path observes the [registration time budget](0_3_cuda-hook.md#process-exit-and-slot-pressure-notifications). Use the original record directly. Retries never look up the address again, repeat a CUDA free or reverify an already completed synchronization. Across concurrent retries and repeated synchronizations, exactly one refund may succeed. Charges remain part of the quota check until refunded.

A process-local lock continues to protect pointer lookups and state transitions. VMM handles retain their existing lookup and reference rules. The shared v3 ledger, managed memory category and MPS calibration rules remain unchanged. Both pending states occupy entries in the fixed-size table. A prolonged lack of completion evidence or persistent ledger unavailability can exhaust the table. Handle retained pool backing according to the [existing accounting rules](#known-limitation-of-memory-pool-reuse).

## MPS calibration and deduplication

The client reads `cudaMemGetInfo().free` in its own CUDA context. Subtract `free` on the same GPU from the effective per-process MPS quota `L` to obtain `M`, the client's MPS quota consumption. The effective quota must account for the server setting and any tighter client limit. Accept a reading only if connection confirmation remains valid, the quota is known and the sample is attributable to that process's quota. When confirmation is revoked or expires, exclude the adjustment from quota calculations. After confirmation is restored, take a fresh sample. Before committing it, recheck that the confirmation, process, GPU and effective quota still match.

Mark calibration unavailable on connection fallback, an unknown effective quota or an anomalous reading. If the effective client limit cannot be verified, locate the record again by process identity under the shared ledger lock and clear its adjustment. Use a fresh sample when verification becomes possible again. Removing a client override environment variable alone does not prove that an initialized CUDA client's actual limit has changed. See [connection confirmation rules](0_3_1_quota-switching.md#valid-mps-confirmation) and [NVIDIA MPS memory limits and cudaMemGetInfo](https://docs.nvidia.com/dynamo/many-model-serving/per-gpu-compute-and-memory-limits-with-mps).

Key each calibration entry by **lease generation, process identity and physical GPU**. Use the host PID and start time for the process and a stable device identifier for the GPU. CUDA contexts, container-local device ordinals and repeated samples do not create additional charges. Multiple contexts in one process share a single valid snapshot per GPU. A new valid snapshot replaces the previous one. For exited processes, follow node reconciliation rules and remove the adjustment once the MPS client has disconnected and the old ownership relationship has ended.

At a consistent sampling point, `H_overlap` is the portion of the process's committed Hook usage already counted in `M`. Examples include ordinary allocations, active pool allocations and unshared VMM allocations verified to appear in MPS readings on the target configuration. If API limit coverage is unknown, the Hook checks the quota. Include an allocation in the overlap only after verifying that MPS counts it. The calibration adjustment is `max(0, M - H_overlap)`. It captures overhead such as contexts, kernel local memory and pool retention. Keep all committed Hook usage and add only the net adjustment for each process and GPU. If a reading conflicts with the verified overlap, investigate the data first. Never use the difference to cancel committed Hook usage.

### Synchronous Hook reservations remain in effect

For each supported allocation, register and reserve synchronously under the shared ledger lock before calling the underlying CUDA allocator. When the Hook enforces the quota, check projected usage under the same lock according to the [single-process and multiprocess rules](0_3_1_quota-switching.md). In single-process accounting-only mode, reservations track in-flight usage and support concurrent mode changes. Roll back on failure and convert the reservation to committed usage on success. Aggregate checks include **committed Hook usage, in-flight reservations and valid MPS calibration adjustments**. Calibration updates only the adjustment. Refund the corresponding Hook charge according to synchronous completion, asynchronous completion or the lifetime of the reference.

Samples must align `free` and `H_overlap` to a consistent state for the same process and GPU. Discard and retry samples that span an allocation, free or asynchronous state change. Exclude uncommitted reservations when deriving `H_overlap`. If no valid sample is available, continue existing Hook and MPS enforcement and mark MPS calibration unavailable. This adjustment calibrates application-level quotas. Hard physical memory isolation has separate acceptance criteria.

### Calibration triggers and timing

1. **Initial sample.** After CUDA context initialization, confirmation of a connection to this lease's MPS server and verification of the effective limit, establish the first valid snapshot for the process and GPU.
2. **Periodic sampling.** The first release starts with a regular refresh interval of about **10 ms**. Once due, sample at the next verifiable safe point, such as completion of a synchronous allocation or an existing application stream synchronization. The interval throttles sampling. Infrequent safe points can delay a sample beyond the interval. Allocation and free paths retain synchronous accounting and reservations.
3. **Refresh on key events.** Mark affected snapshots for refresh on context creation or destruction, first kernel execution or module loading that could increase internal overhead, thread stack limit changes and pool trims. Prioritize a refresh at a consistent point after the operation. Key events can bypass the normal interval. Near the quota with a refresh pending, obtain a consistent new reading before deciding or use a verifiable conservative limit.

Call CUDA for sampling outside the shared ledger lock. When committing an adjustment, recheck under the lock that allocation, free and asynchronous completion states remained consistent throughout sampling. Publish only samples matching the current lease generation and process identity. Calibration updates only the adjustment and never refunds committed usage or in-flight reservations. A dedicated sampling thread must bind to an existing CUDA context and pass the same consistency checks. The first release favors existing safe points on workload threads. Internal driver overhead may remain unaccounted for between periodic adjustments.

### Known limitation of memory pool reuse

The Hook refunds logical usage after a pool allocation has been freed and the free has completed. If the pool retains backing memory, MPS may continue charging it. Attributable retained memory that can be deduplicated remains in the calibration adjustment. A subsequent `cudaMallocAsync` request from the same pool still reserves the requested bytes synchronously. Near the quota, the Hook may return OOM before calling CUDA even when the pool could reuse existing backing without increasing actual usage.

Tests on the board confirmed that pools can retain backing after a free. Early OOM is a possible consequence inferred from the current reservation rules. Detecting reuse within the same pool and offsetting the reservation is a future optimization outside first-release implementation and acceptance testing.

### Managed memory accounting

On the verified combination of Jetson Orin and legacy MPS, count bytes requested through `cudaMallocManaged` toward committed Hook usage. Exclude them from `H_overlap` and never add them a second time to the aggregate. The first managed memory request triggers an aggregate Hook check even for a single CUDA process. While managed memory usage or reservations remain, the process's other covered requests also undergo aggregate checks. If platform behavior changes, verify whether MPS readings include managed allocations before adjusting the overlap classification. Record physical residency separately.

### VMM IPC accounting

Track VMM IPC charges and lifetime per physical allocation. Multiple processes can import a shared FD or handle, so deduplication by PID and GPU can still double-count memory. Supporting this path requires a stable allocation identifier at creation or export and reference tracking on import, map, unmap and release. Refund the charge only when the last reference retaining the backing is released. Quota ownership for sharing between containers requires a separate definition.

First-release MPS calibration covers unshared allocations. Verify that controlled images using calibration do not depend on VMM IPC. If a shared allocation cannot be attributed or deduplicated, mark MPS calibration unavailable for the affected aggregate. Covered Hook paths continue reserving synchronously. Full cross-process reference accounting still requires implementation and acceptance testing.

## Multiprocess calibration results

Tests ran on Jetson Orin NX with CUDA 12.6 and legacy MPS 12060. Two CUDA processes in the same container connected to the same MPS server. Each of three quota configurations ran twice. Both processes had 384 MiB each, both had 512 MiB each, or only A had a tighter 256 MiB limit on a 384 MiB server. The tests verified client identities throughout and aligned readings at synchronized stages. MPS calibration used each process's effective quota.

| Scenario | Observed result |
| --- | --- |
| Both processes initialize contexts | MPS charged 31.36 MiB each, totaling 62.73 MiB. The Hook recorded 0. |
| A runs a kernel using 8 KiB of local memory per thread | A's MPS consumption rose by 84.06 MiB. Neither B's reading nor the Hook ledger showed the increase. |
| B requests 80 MiB from an asynchronous pool | MPS counted 96 MiB of pool retention. The Hook initially charged 80 MiB and refunded 80 MiB after free and synchronization. MPS continued charging 96 MiB until trim. |
| Mixed ordinary allocations, pools, kernels and managed memory | MPS totaled 354.79 MiB and the Hook totaled 192 MiB, including 112 MiB of overlap and 80 MiB of separately tracked managed memory. Direct addition gives 546.79 MiB. Deduplication gives 434.79 MiB. |
| One process creates two contexts on the same GPU | Both contexts reported 174.73 MiB of process quota consumption. Count it once. |
| Two processes share the same 80 MiB of VMM backing | MPS charged the exporter and importer an additional 80 MiB each. After the exporter released its reference, the importer could still access the data and was still charged 80 MiB. |
| A exits | Once the MPS client list confirmed A's disconnection, only B's 31.36 MiB remained in the aggregate. |

The on-device report, reproduction commands and raw data are at `/home/nvidia/shouren/mps-legacy-20261214-4j4EQn/cal.ZSA2pL/report.md`.

## Measured sampling overhead and timing

On the current Orin under MPS, a standalone `cudaMemGetInfo()` call took **0.99 μs** at P50 and **1.06 μs** at P99. Five benchmark rounds used the same temporary Hook with logging disabled and 1 MiB allocation/free pairs. The asynchronous path synchronized every 32 pairs. Relative to the baseline without sampling, sampling on every allocation and free increased median time by **0.87%** on the synchronous path and **9.79%** on the asynchronous path. With safe-point sampling at roughly 10 ms intervals, both changes were within the variability of this test. The asynchronous path changed by **+0.22%**. Under continuous synchronous allocation pressure, a dedicated 10 ms sampling thread bound to an existing context produced no sample eligible for commit.

In the two-process test, A's kernel raised the MPS adjustment by **84.06 MiB**. To reproduce the periodic sampling window, the test delayed the next refresh by about 150 ms. B successfully requested 64 MiB using the old sample. The same request returned OOM after refresh. When an event-triggered refresh ran after A's kernel completed and before B could allocate, B's first 64 MiB request was rejected. Both runs verified synchronous reservations within the remaining quota after refresh.

The on-device report is at `/home/nvidia/shouren/mps-legacy-20261214-4j4EQn/periodic.60VQBq/report.md`.

For node reconciliation after frees and abnormal exits, see [0.2.1 Server leases, lifecycle and cleanup](0_2_1_server-lifecycle.md).

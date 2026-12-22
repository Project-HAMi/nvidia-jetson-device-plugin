# 0.3.1 Switching between MPS and Hook enforcement

**English** | [简体中文](0_3_1_quota-switching_cn.md)

Parent [0.3 CUDA Hook](0_3_cuda-hook.md)

| Client state and allocation path | Hook behavior | MPS behavior |
| --- | --- | --- |
| One process, valid MPS confirmation, verified limit coverage for this API and no managed memory | Register, reserve, account for usage and record outcomes from the first request. Use reservations for accounting and subsequent mode changes. Delegate quota checks to MPS. | Enforce the per-process limit. |
| One process requesting managed memory or with managed memory held or in flight | Check aggregate usage for this and subsequent covered requests. Return OOM before calling the underlying CUDA allocator if projected usage exceeds the quota. | Continue enforcing the per-process limit on covered paths. |
| A second or subsequent CUDA process joins | Register, check aggregate usage and reserve under the same interprocess lock. All processes check the shared balance on subsequent covered requests. | Continue enforcing the per-process limit. |
| MPS confirmation missing, revoked or expired, or coverage of this API uncertain | Enforce the quota in the Hook from the first request on paths with accounting support. Reject requests if initialization or ledger state is unreliable. | Verified process-level limits remain in effect. |

A process identity consists of its PID and start time and is bound to the current container and lease generation. When the Hook checks the shared quota, projected usage includes committed usage, other in-flight reservations, valid MPS calibration adjustments and the current request. Count the current request exactly once. Aggregate checks begin as soon as the second process registers so two clients cannot each consume the full MPS limit. For a 128 MiB quota, if A holds 80 MiB, B's request for 80 MiB returns OOM. B can retry after A frees its memory. In tests on the board, deferring checks until the third process allowed two clients to hold 160 MiB simultaneously.

The Hook selects the mode and reserves managed memory under the same lock. The first managed memory request immediately triggers an aggregate check. While any committed managed memory or pending managed memory reservation remains, subsequent covered ordinary allocations must also pass the aggregate check. If sampling has already detected excess usage, the next request subject to Hook enforcement returns OOM before allocation.

The Hook reserves memory before calling the underlying CUDA allocator. It rolls back immediately on driver failure and credits a successful free at the completion point defined for the API. Once all managed allocations and reservations have been released, accounting-only mode resumes if there is still just one process and the MPS limit is confirmed. When returning from multiple processes to one, the Manager must also verify that the other processes have exited, their MPS clients have disconnected and the ledger has been reconciled. The Hook continues aggregate enforcement until these checks pass.

## Valid MPS confirmation

The Manager verifies the same lease generation, MPS server instance, client process identity and physical GPU. Both server and client identities must distinguish reused PIDs. Before reading the client list, record the candidate host process's start time. After reading the list, check the container PID, ledger mount and start time, then check them again before publishing. If any evidence is missing or inconsistent, treat the client's confirmation as unknown. Confirmation requires positive evidence linking the client to the current server and proof that the lease's effective MPS limit for that client on that GPU is at most the container quota. Server configuration can contribute to this evidence. If a client limit is set, use the verifiable effective value for decisions and sampling. An old PID, a written configuration or an active heartbeat alone leaves confirmation unknown. See [NVIDIA MPS memory limits](https://docs.nvidia.com/deploy/mps/latest/when-to-use-mps.html#mps-device-memory-limit).

| Observation | How confirmation changes |
| --- | --- |
| Reconciliation succeeds with complete evidence | Publish a new confirmation with the start time of the round, the verified identities and the effective limit. Accept results only for the same generation and current identities. |
| Query error, timeout, unparseable result or missing evidence | The Manager revokes affected confirmations when it detects failure. The next Hook check treats them as unknown. If the ledger is temporarily unwritable, the old confirmation retains its original deadline and the Hook falls back on its own at expiry. |
| Verified client disconnect, server replacement or change of identity or effective limit | Revoke the old confirmation immediately. Record a verified disconnection as disconnected and incomplete evidence as unknown. After server recovery or client reconnection, require full successful verification before confirming again. Late responses must never supersede a newer revocation. |
| Manager stops, refresh stalls or a check is missed | The Hook falls back automatically when the old confirmation expires. On startup or restart, the Manager treats inherited confirmations as unknown until it can establish new ones from fresh observations. |

## Validity period

Keep the **20-second** reconciliation interval. The initial confirmation lifetime is **35 seconds**, allowing a small scheduling margin over the current 20-second interval and 12-second timeout per round. Record actual refresh intervals and fallback behavior during on-device acceptance testing. After expiry, the application continues with Hook enforcement. See the [current reconciliation interval](../../internal/node/transport.go) and [timeout per round](../../internal/node/types.go).

Validity begins when the check that produced the confirmation started. Only a fresh successful verification can extend the deadline. Replaying an old result, a Hook heartbeat or a calibration sample cannot renew it. The Hook requires the current time to be strictly earlier than the deadline. On Jetson, the Manager and Hook use comparable `CLOCK_BOOTTIME` timestamps from the same node boot, including time spent suspended. Treat confirmation as unknown if timestamps are missing, unreadable, incomparable, earlier than the start of verification or from different boots. See [Linux clock definitions](https://man7.org/linux/man-pages/man2/clock_gettime.2.html).

On the current Jetson Orin platform, only the ordinary `cuMemAlloc_v2` path, including calls that actually reach that entry point, may delegate quota decisions to MPS. The Hook uses CUDA interfaces at runtime to verify a single integrated GPU, the current context and attributable memory readings under a valid MPS confirmation. If evidence of platform capabilities, the effective client limit or coverage for this API is missing, the Hook enforces the quota. No fixed CUDA version match is required. Asynchronous pool allocations, VMM and similar paths use shared quota checks by default.

For every supported request, the Hook rechecks confirmation and the current API under the shared ledger lock before reserving memory. Revocation or expiry does not establish process exit or lease termination. Requests already inside CUDA commit or roll back under the original rules. The new Hook treats older ledgers without confirmation metadata as unknown and preserves existing layouts at runtime. Before deploying this revision, drain containers that still have the old Hook loaded. New allocations must use matching releases of the Manager and Hook.

See [0.3.2 CUDA memory accounting and its limits](0_3_2_memory-accounting.md) for the conditions on each allocation path. Deduplicate [MPS calibration adjustments](0_3_2_memory-accounting.md#mps-calibration-and-deduplication) by process and GPU. [Calibration triggers](0_3_2_memory-accounting.md#calibration-triggers-and-timing) include periodic refreshes and key events. Synchronous quota checks, reservations and rollbacks continue to follow the process modes defined here.

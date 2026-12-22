# 0.2 MPS Server

**English** | [简体中文](0_2_mps-server_cn.md)

Parent [0 Goals and scope](0_goal.md)

## Node management and on-demand startup

When the Manager receives a new valid `Allocate` request, it starts an MPS server, sets and reads back the per-client limit and manages the lease and ledger throughout their lifetime. It tracks connections and reclamation by correlating runtime containers, host PIDs, process start times and the server's client list.

In tests with legacy MPS 12060, limits `< 1024 MiB` read back exactly in `M` units, such as `1023M`. For limits `>= 1024 MiB`, `get_device_pinned_mem_limit` rounds down to whole `G` or `T` units. For example, `1024M`, `1536M` and `2047M` all read back as `1G`, while `2048M` reads back as `2G`. The MPS server applies the exact byte count and records it in `server.log`, for example `0x60000000 bytes`.

For limits `< 1024 MiB`, the Manager requires an exact match with `<N>M`. For limits `>= 1024 MiB` reported in coarse `G` or `T` units, it must also check that the last device 0 limit entry for the same `Server <pid>` in the lease's `server.log` equals exactly `N × 1048576` bytes. Entries for other PIDs must never supersede the target PID's entry. The last entry includes any recognizable target limit line still being written. Verification must fail if the log cannot be read or scanned, the latest entry is truncated, malformed, out of range or missing, or the byte count differs. Never fall back to an older entry. Startup polling may retry, but on timeout it must preserve the last actual verification error so the timeout does not obscure the root cause.

Each target node runs one Manager instance. It starts and manages the legacy MPS daemon and server directly in the Manager container. These processes exit with the container. Node mounts share the ledger, lease records and pipe directories. The plugin requests allocations and lease checks over a restricted node-local socket. See [deployment with two DaemonSets](0_5_image-and-helm.md#daemonsets-and-permissions) and the [Kubernetes v1.28 Device Plugin API](https://github.com/kubernetes/kubernetes/blob/v1.28.0/staging/src/k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1/api.proto).

Each new container resource allocation gets a dedicated legacy MPS daemon and server with its own pipe. Startup and re-registration recover existing leases. New allocations trigger new instances. Reclaiming an allocation shuts down its instance, and later allocations create fresh instances. The server limit applies per CUDA client process. See [0.1.2 Container allocation](0_1_2_container-allocation.md) and [0.3.1 Switching between MPS and Hook enforcement](0_3_1_quota-switching.md).

## Server configuration

| Flag | Description |
| --- | --- |
| `--mps-max-servers` | Optional safety limit on the number of instances, including servers being created, allocated or awaiting reclamation. |
| `--mps-uid`, `--mps-gid` | Host UID and GID for MPS. Tests on the board use `1000:1000`. |
| `--mps-pipe-root`, `--mps-log-root`, `--state-dir` | Node-local directories. Candidate paths are `/run/jetson-mps`, `/var/log/jetson-mps` and `/var/lib/jetson-mps`. The ledger lives with the lease in the node state directory. |

## Further reading

- [0.2.1 Server leases, lifecycle and cleanup](0_2_1_server-lifecycle.md)

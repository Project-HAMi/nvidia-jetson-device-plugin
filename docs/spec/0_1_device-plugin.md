# 0.1 Device Plugin

**English** | [简体中文](0_1_device-plugin_cn.md)

Parent [0 Goals and scope](0_goal.md)

## Registration and health

The plugin registers `gpumem` and reports device health. For each container in `Allocate`, it counts device IDs to determine MiB and asks the Manager to create the server, Hook configuration and ledger. The plugin receives only device IDs. The kubelet applies the returned devices, environment variables and mounts to the corresponding container. If enabled, `PreStartContainer` also uses only device IDs to check the local allocation.

The Manager reads the stable memory ID range and lease state, then checks existing servers, sockets and ledgers. The plugin establishes a Manager session, starts its gRPC endpoint and registers with the kubelet. An empty node has zero servers after registration. Re-register after a kubelet restart while retaining the original IDs and allocation mappings.

Under the [quarantine and recovery rules](0_2_1_server-lifecycle.md#quarantine-and-device-health), `ListAndWatch` polls the Manager for device IDs whose leases are quarantined, retiring or failing health checks. It reports these IDs as `Unhealthy` so the kubelet avoids them and reduces allocatable capacity. Active, healthy reservations stay `Healthy`. After the initial report, send updates only when the unavailable set changes. A Manager error during `Allocate` or `PreStartContainer` triggers an immediate refresh.

The plugin keeps the latest trusted snapshot in memory with concurrency protection. If the Manager becomes unreachable or a `ListAndWatch` stream reconnects, reuse that snapshot until a new query succeeds. On cold start without a trusted snapshot, report all devices as `Unhealthy`. A failed query must never count as an empty quarantine list. Send actual health immediately after the first successful query. Health guides scheduling and device selection only. It cannot establish or extend an MPS confirmation for the Hook.

The plugin and Manager run in separate DaemonSets. Restarting, upgrading or rolling back a compatible plugin must preserve allocated servers, ledgers and running CUDA clients. Either Pod can start first. If the Manager is unreachable, `Allocate` and `PreStartContainer` must never succeed without verification. Reconnect when the socket returns without recreating workload leases.

## Pod Informer

The plugin uses the `spec.nodeName` field selector to list and watch local Pods. It filters for containers in `spec.containers` requesting the resource named by `--resource-name`. Its service account needs `list` and `watch` on Pods in the target namespaces. [Kubernetes field selectors](https://kubernetes.io/docs/concepts/overview/working-with-objects/field-selectors/#list-of-supported-fields)

The plugin forwards Pod UID, namespace, name and termination or deletion events to trigger [lease reconciliation](0_2_1_server-lifecycle.md#lease-reconciliation-and-reclamation). Also reconcile on initial informer sync and relisting after reconnect. Unsynced caches, interrupted watches and transiently missing entries leave state unconfirmed. `Allocate` and `PreStartContainer` continue to use only device IDs.

## Resource configuration

| Flag | Meaning |
| --- | --- |
| `--resource-name` | Defaults to `jetson.nvidia.com/gpumem`. Validate the extended resource name at startup. |
| `--gpumem-capacity-mib` | Required positive integer. The schedulable budget advertised by the node. |

Each node registers one memory resource. The scheduler accounts in MiB. Available node resources, instance limits and startup timeouts may prevent on-demand server creation. Roll back uncommitted reservations and report the cause. Use one allocation policy per physical GPU to prevent another plugin from scheduling it for exclusive use.

See [Image builds and Helm deployment](0_5_image-and-helm.md) for image entrypoints, Helm values and flags, node selection and host mounts.

## Related specifications

- [0.1.1 Extended resources and Quantity](0_1_1_gpu-memory-resource.md)
- [0.1.2 Allocate, PreStart and container injection](0_1_2_container-allocation.md)

See [0.2 MPS Server](0_2_mps-server.md) for server creation and cleanup.

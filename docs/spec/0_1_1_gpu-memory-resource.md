# 0.1.1 Extended resources and Quantity

**English** | [简体中文](0_1_1_gpu-memory-resource_cn.md)

Parent [0.1 Device Plugin](0_1_device-plugin.md)

In the first release, `jetson.nvidia.com/gpumem` represents an application-level CUDA memory quota for a controlled container. Accounting uses the bytes requested through covered CUDA allocation calls. See [0 Goals and scope](0_goal.md).

Pod requests and limits use Kubernetes `resource.Quantity`. An extended resource must have an **integer value**. When both request and limit are present, they must match. The plugin sends device IDs through `ListAndWatch`. The kubelet publishes their count as capacity. The protocol has no device weight or unit field. `Allocate` receives only the device IDs for the container. [Extended resources](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/#extended-resources) · [Kubernetes Quantity](https://kubernetes.io/docs/reference/kubernetes-api/definitions/quantity-resource/) · [Device Plugin gRPC definitions for v1.28](https://github.com/kubernetes/kubernetes/blob/v1.28.0/staging/src/k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1/api.proto)

| Pod value | API value | Interpretation |
| --- | ---: | --- |
| `"128"` | 128 | Requests 128 IDs, equivalent to 128 MiB. |
| `"128Mi"` | 134217728 | Valid Quantity syntax, but requests 134217728 IDs, exceeding node capacity. |
| `"128MiB"` | Invalid | This document uses `MiB` as a unit. The binary suffix in Quantity syntax is `Mi`. |
| `"0.5"` | 0.5 | The API server rejects fractional extended resources. |

Each device ID represents 1 MiB (1048576 bytes). With a budget of 4096 MiB, the plugin reports 4096 stable IDs starting at `mem-000001`. Templates or separate configuration fields may accept `128Mi` if they convert it to an integer count of MiB when generating the Pod.

```yaml
resources:
  requests:
    jetson.nvidia.com/gpumem: "128"
  limits:
    jetson.nvidia.com/gpumem: "128"
```

Node capacity determines the memory budget available for scheduling. Orin's CPU and integrated GPU share DRAM. Measure usage and reserve space for the OS, CPU workloads, MPS processes and driver overhead. CUDA contexts and driver overhead may also reduce the share available for application buffers. [CUDA for Tegra memory architecture](https://docs.nvidia.com/cuda/cuda-for-tegra-appnote/#memory-management)

See [0.1.2 Allocate, PreStart and container injection](0_1_2_container-allocation.md) for how requests translate to server and ledger limits.

# Jetson GPU Memory Device Plugin for Kubernetes

**English** | [简体中文](README_cn.md)

This Kubernetes device plugin lets workloads on NVIDIA Jetson Orin request GPU memory in **1 MiB units**. Set the default resource `jetson.nvidia.com/gpumem` to `128` to request 128 MiB for a container. All CUDA processes in that container share the quota.

Jetson's CPU and integrated GPU share system memory. NVIDIA Multi-Process Service (MPS) limits each CUDA client. A preloaded CUDA Hook tracks usage across processes and enforces the container quota without NVML. **Enforcement is application-level** and covers supported CUDA calls in controlled workload images. It does not guarantee physical memory isolation. See the [design and supported CUDA paths](docs/spec/0_goal.md).

## Build the image

```sh
export IMAGE_REPOSITORY=registry.example.com/jetson/jetson-gpumem
export IMAGE_TAG=dev-$(git rev-parse --short HEAD)
make image IMAGE="$IMAGE_REPOSITORY:$IMAGE_TAG"
make image-push IMAGE="$IMAGE_REPOSITORY:$IMAGE_TAG"
```

The multi-stage build loads a Linux arm64 image locally. On amd64, use a Buildx builder that can run the arm64 CUDA compilation stage on an arm64 worker or through emulation. Authenticate to the registry with Docker before pushing. Record the image digest, chart version, source revision, and matching Manager and Hook versions for each release. Use unique tags and verify the running image digests for both DaemonSets and the installer during upgrades.

For private networks, set `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY` and Go module settings as needed. To use internal base images, set `GO_BUILD_IMAGE`, `HOOK_BUILD_IMAGE` and `RUNTIME_IMAGE`.

```sh
export HTTPS_PROXY=http://proxy.corp.example:3128
export NO_PROXY=localhost,127.0.0.1,goproxy.corp.example,registry.corp.example
GOPROXY=https://goproxy.corp.example GONOPROXY=none \
  make image IMAGE="$IMAGE_REPOSITORY:$IMAGE_TAG"
```

For authenticated proxies, point `BUILD_HTTP_PROXY_FILE`, `BUILD_HTTPS_PROXY_FILE` or `BUILD_ALL_PROXY_FILE` to a file containing the full proxy URL. For private Go modules, set `GO_NETRC_FILE` to the path of a netrc file. BuildKit mounts these files as secrets. Configure proxies, trusted CAs and registry credentials for pulls and pushes on the Docker daemon or BuildKit builder. See [Building on private networks](docs/spec/0_5_image-and-helm.md#internal-builds-and-proxies).

## Install and test a workload Pod

Follow the [chart preflight checks](charts/jetson-gpumem/README.md#node-preflight-checks) to verify JetPack, the RuntimeClass and the node budget before labeling the node. Replace the example budget of 4096 MiB with a value measured on your hardware.

```sh
kubectl label node jetson-orin jetson.nvidia.com/gpumem-group=default
helm upgrade --install jetson-gpumem ./charts/jetson-gpumem \
  --namespace jetson-system --create-namespace \
  --set-string image.repository="$IMAGE_REPOSITORY" \
  --set-string image.tag="$IMAGE_TAG" \
  --set gpumem.capacityMiB=4096
kubectl -n jetson-system get daemonsets,pods -o wide
kubectl describe node jetson-orin
```

Save the example below as `pod.yaml`. Replace the placeholder with a **workload image** whose entrypoint runs CUDA code and preserves the injected `LD_PRELOAD`. This Pod requests 128 MiB. Use the device groups from your node. The example uses the groups on the test board.

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: jetson-quota-smoke
spec:
  restartPolicy: Never
  runtimeClassName: nvidia
  securityContext:
    runAsUser: 1000
    runAsGroup: 1000
    supplementalGroups: [44, 104]
  containers:
    - name: cuda
      image: registry.example.com/workloads/jetson-cuda:version
      resources:
        requests:
          jetson.nvidia.com/gpumem: 128
        limits:
          jetson.nvidia.com/gpumem: 128
```

```sh
kubectl apply -f pod.yaml
kubectl logs jetson-quota-smoke
```

Before upgrading, rolling back or uninstalling, take the affected nodes out of service and drain workloads as described in the [chart operations guide](charts/jetson-gpumem/README.md#upgrades-rollbacks-and-removal).

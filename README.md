# GPUBridge

I built GPUBridge because I wanted an affordable way to run GPU jobs through
Kubernetes without buying a GPU or paying for an idle GPU node.

Submit a `GPUJob` with `kubectl`, follow its logs, and check the result from
your cluster. GPUBridge runs the job on a remote GPU through [Modal](https://modal.com/).
The GPU stays remote; it doesn't appear as a device on your Kubernetes nodes.

![GPUBridge checks job policy in Kubernetes, then simulates the job locally or runs it on a Modal GPU.](docs/diagrams/architecture.svg)

## Quick start

Try the operator locally with a **simulated GPU job**. No GPU, Modal account,
or cloud credits are required.

With Docker running and `kind`, `kubectl`, Go 1.26, and Make installed, run
these commands from the repository root:

```sh
kind create cluster --name gpu-bridge
make docker-build IMG=gpu-bridge:dev
kind load docker-image gpu-bridge:dev --name gpu-bridge
make deploy IMG=gpu-bridge:dev
kubectl rollout status -n gpu-bridge-system deployment/gpu-bridge-controller-manager
kubectl rollout status -n gpu-bridge-system deployment/gpu-bridge-log-controller
```

Register the sample workload and submit your [first job](examples/job.yaml):

```sh
kubectl create namespace team-research
kubectl -n team-research apply -f config/logs/access.yaml
kubectl apply -f config/samples/bridge_v1alpha1_gpuworkload.yaml
kubectl apply -f examples/quota.yaml
kubectl apply -f examples/job.yaml
kubectl get gpujobs -n team-research -w
```

The job should go from `Running` to `Succeeded` in about a minute. Press
Ctrl+C to stop watching. To remove the demo cluster, run
`kind delete cluster --name gpu-bridge`.

## Using a real GPU

Start with the [Modal T4 benchmark](docs/guide.md#modal-t4-trial) or
[train a handwritten digit classifier](docs/guide.md#train-mnist-and-run-local-inference)
and run it locally. Both examples use Modal credits.

## Documentation

- [Workloads, logs, and troubleshooting](docs/guide.md)
- [Python training projects, datasets, and checkpoints](docs/training.md)
- [Controller design](docs/design.md) and [monitoring](docs/observability.md)
- [Permissions and shared-cluster setup](docs/identity.md)

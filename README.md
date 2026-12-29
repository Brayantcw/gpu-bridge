<p align="center">
  <img src="assets/gpu-bridge.svg" width="352" alt="A pixel-art bridge connecting a Kubernetes cluster to a GPU chip">
</p>

# GPUBridge

I built GPUBridge to run affordable GPU jobs through Kubernetes without
buying a GPU or paying for an idle GPU node.

Submit a `GPUJob` with `kubectl`. GPUBridge checks the namespace quota,
runs the workload on [Modal](https://modal.com/), and brings the logs and
results back to Kubernetes. The GPU stays remote.

## Try it locally

This one-minute demo simulates a GPU job. You need Docker, kind, kubectl,
Go 1.26 and Make. No cloud account or credits required.

```sh
kind create cluster --name gpu-bridge
make docker-build IMG=gpu-bridge:dev
kind load docker-image gpu-bridge:dev --name gpu-bridge
make deploy IMG=gpu-bridge:dev

kubectl create namespace team-research
kubectl apply -k config/samples
kubectl -n team-research apply -f config/logs/access.yaml
kubectl apply -f examples/quota.yaml
kubectl apply -f examples/job.yaml
kubectl get gpujobs -n team-research -w
```

Press Ctrl+C to stop watching. Once the log pod appears, follow it with
`kubectl logs -n team-research -f gpujob-matmul-smoke`.

**Explore:** [Architecture](docs/diagrams/architecture.svg) ·
[Training](docs/diagrams/training.svg) · [Logs](docs/diagrams/logs.svg) ·
[Examples](examples/) · [Development and roadmap](AGENTS.md)

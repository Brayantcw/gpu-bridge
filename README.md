<p align="center">
  <img src="assets/gpu-banner.svg" width="100%" alt="GPUBridge — a winking dual-fan graphics card beside a suspension bridge">
</p>

<h1 align="center">GPUBridge: on-demand GPUs for Kubernetes jobs</h1>

<p align="center">
  <a href="https://github.com/Brayantcw/gpu-bridge/actions/workflows/test.yml"><img alt="Tests" src="https://github.com/Brayantcw/gpu-bridge/actions/workflows/test.yml/badge.svg"></a>
  <a href="https://github.com/Brayantcw/gpu-bridge/actions/workflows/test-e2e.yml"><img alt="End-to-end tests" src="https://github.com/Brayantcw/gpu-bridge/actions/workflows/test-e2e.yml/badge.svg"></a>
  <img alt="Built with Go" src="https://img.shields.io/badge/built%20with-Go-58F5C5?labelColor=0B112D">
</p>

I built GPUBridge to run affordable GPU jobs through Kubernetes without
buying a GPU or paying for an idle GPU node.

Submit a `GPUJob` with `kubectl`. GPUBridge checks your namespace quota,
runs the job on a remote GPU through [Modal](https://modal.com/), and
brings the logs and results back to Kubernetes.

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

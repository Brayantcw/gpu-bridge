# GPUBridge

Run a GPU job from a Kubernetes cluster that has no GPUs.

I want to develop on my laptop, submit a short inference benchmark with
`kubectl` and pay for a remote GPU only when I need it. On a cluster shared
by several teams, I also want to know who submitted each job, how long it
waited and how much of the team's budget it used.

**Status: design only.** There is no controller or installed API yet. The
[example resources](examples/) describe the interface we want to build.

## What runs where

```mermaid
flowchart LR
    subgraph Local Kubernetes
        User[kubectl] --> Job[GPUJob]
        Job --> Controller[GPUBridge controller]
        Policy[GPUQuota] --> Controller
        Catalog[Workload catalog] --> Controller
        Controller -->|status| Job
    end
    Controller -->|submit, poll, cancel| Modal[Deployed Modal Function]
    Modal --> GPU[Remote GPU]
```

Kubernetes owns the request. Modal runs the workload and allocates the GPU.
The GPU never appears as a local device or as `nvidia.com/gpu` on a node.
Existing CUDA pods cannot use it transparently. GPUBridge is for discrete
jobs, not for testing GPU drivers, MIG configuration or Kubernetes device plugins.

## A first job

The platform team registers a benchmark called `matmul-a10-v1`. The catalog
maps it to a deployed Modal Function running on one A10. The tenant selects
that workload, not arbitrary code or a provider account.

```yaml
apiVersion: bridge.brayanto.dev/v1alpha1
kind: GPUJob
metadata:
  name: matmul-smoke
  namespace: team-research
spec:
  workloadRef: matmul-a10-v1
  timeoutSeconds: 120
```

Once the operator exists, the intended workflow is:

```sh
kubectl apply -f examples/quota.yaml
kubectl apply -f examples/job.yaml
kubectl get gpujobs -n team-research -w
kubectl describe gpujob matmul-smoke -n team-research
```

Deleting the job requests cancellation. A job that already finished stays
available for inspection until deleted. The examples assume the namespace exists.

## First milestone: no GPU bill

Build a Go controller with Kubebuilder and a fake provider. Run it against
kind with no cloud credentials. Submit two jobs to a namespace with a limit
of one GPU. The second must wait. Restart the controller while the first job
is running, then delete it. The second job should start only after the first
has stopped, and neither job should be submitted twice.

That test is the starting point. It exercises the hard part of borrowing
compute: keeping local state consistent with a remote job that can outlive
the process that submitted it.

## After the first milestone

1. **Modal:** deploy one Python benchmark, verify the reported device and
   result, and measure queue time, cold start and execution separately.
2. **Shared clusters:** add cost reservations, per-tenant usage reports and
   tests for simultaneous submissions from different namespaces.
3. **Observability:** expose queue depth, completion time, failures and
   estimated spend to Prometheus. Explore a `kroak` view once the API settles.

See [controller design](docs/design.md) for lifecycle, failure handling,
access boundaries and open questions.

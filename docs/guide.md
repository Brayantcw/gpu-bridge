# GPUBridge guide

Run commands from the repository root. Start with the [local quick start](../README.md#quick-start)
before trying the [queue demo](#queue-and-cancellation), [Modal T4 trial](#modal-t4-trial)
or [MNIST training](#train-mnist-and-run-local-inference).

## What runs where

[![Admission checks the job, quota, workload and optional dataset. Execution selects a provider and records paid usage.](diagrams/architecture.svg)](diagrams/architecture.rdraw)

[Editable RustyDraw diagrams and source files](diagrams/README.md)

Kubernetes owns the request. Modal runs the workload and allocates the GPU.
The GPU never appears as a local device or as `nvidia.com/gpu` on a node.
Existing CUDA pods cannot use it transparently. GPUBridge is for discrete
jobs, not for testing GPU drivers, MIG configuration or Kubernetes device plugins.

## Queue and cancellation

With the local cluster running, submit two fresh jobs to the one-slot queue:

```sh
sed 's/matmul-smoke/matmul-first/' examples/job.yaml | kubectl apply -f -
sed 's/matmul-smoke/matmul-wait/' examples/job.yaml | kubectl apply -f -
kubectl get gpujobs -n team-research -w
```

The fake provider simulates a 60-second run and a five-second stop delay.
It stores one ConfigMap per active execution in the operator namespace,
keyed by job UID. Jobs are ordered by creation time, then name for ties.
For fairness between different workload names, set `spec.queuePolicy: RoundRobin`
on the namespace's GPUQuota. This preserves FIFO within each workload and
rotates the first workload after each reservation. It does not impose a
workspace-wide concurrency limit.
In another terminal, while the first job is running:

```sh
kubectl rollout restart -n gpu-bridge-system deployment/gpu-bridge-controller-manager
kubectl rollout status -n gpu-bridge-system deployment/gpu-bridge-controller-manager
kubectl delete gpujob matmul-first -n team-research --wait=false
```

The second job waits for cancellation to finish. Completed jobs stay
available for inspection until deleted. Use `make test` for API-server
integration tests, `make lint` with Go 1.26 for linting, and
`kind delete cluster --name gpu-bridge` to remove the local cluster.

## Register a workload

`GPUWorkload` is a cluster-wide catalog entry, not a pool of running GPUs.
Only platform administrators should register entries. The operator reads an
entry by name and checks the namespace's `GPUQuota.spec.allowedWorkloads`
before admitting a job. `GPUJob.status.resolvedWorkload` records the target
used at admission. To change a definition, register a new versioned name.

```sh
kubectl get gpuworkloads
kubectl get gpuworkload matmul-t4-v1 -o yaml
```

To register another Python job, copy [the T4 entry](../examples/modal/workload.yaml),
change its name, `spec.modal.app` and `spec.modal.function`, and set
`resultFormat: discard` for a function that simply returns `None` on success.
`matmul` instead validates the benchmark's JSON result. Deploy the no-argument
function on Modal, apply the entry, allowlist its name in the quota, then
reference it in a new `GPUJob`. No controller rebuild is needed. The catalog
does not deploy code or verify the actual hardware, timeout or retry settings:
keep the deployed function within the same single-T4 trial limits.

## Remote Python logs

<img src="diagrams/logs.svg" width="470" alt="The log controller uses the saved call ID to forward Modal logs to a CPU relay pod and GPU samples to Prometheus. The kubectl plugin can also read Modal logs directly.">

Arrows show data flow. The controller initiates the connection to Modal.
Prometheus is optional and scrapes the controller, not the GPU.

### Native Kubernetes logs

On a cluster deployment, enroll each dedicated job namespace with
`kubectl -n NAMESPACE apply -f config/logs/access.yaml`. This grants the
separate log controller pod creation, read and attach access in that namespace.
The execution controller does not get these permissions. Reapply this file in
each enrolled namespace when upgrading from the single-controller release.
The log worker is independent of job admission. Once a call ID is saved it
creates a CPU-only `gpujob-<job-name>` pod (UID suffix instead of name if
the result would exceed 63 characters). No Modal credentials or service
account token are mounted in this pod.

```sh
kubectl get pods -n gpu-bridge-trial -l app.kubernetes.io/name=gpu-bridge-logs
kubectl logs -n gpu-bridge-trial -f gpujob-t4-progress
kubectl logs -n gpu-bridge-trial gpujob-t4-smoke --timestamps
```

The operator fetches call-specific output roughly every three seconds and
forwards it via Kubernetes attach. Python stdout and stderr stay separate in
the container runtime; `kubectl logs` displays both. The fake provider only
emits lifecycle messages. A completed pod keeps its logs until job deletion,
subject to Kubernetes log rotation and pod garbage collection. Reconnecting
can replay older entries. Use the GPUJob phase as the source of truth if
the relay fails. If a relay exceeds its deadline (for example after host
sleep), the controller can replay a finished call once in `gpujob-replay-<UID>`
without launching it again. For an older job with a saved catalog snapshot, a platform
operator can request replay with `bridge.brayanto.dev/replay-logs=true`.
This requires the target to be allowed in `GPU_BRIDGE_LOG_TARGETS` and
`spec.disableLogRelay` to be false. Jobs without a snapshot require direct logs.

### Direct Modal logs

Build the local plugin and put it on your PATH:

```sh
make kubectl-gpu
export PATH="$PWD/bin:$PATH"
kubectl gpu logs t4-smoke -n gpu-bridge-trial --source stderr --timestamps
kubectl gpu logs t4-smoke -n gpu-bridge-trial --tail 200 -f
```

The plugin reads the job's saved call ID using your kubeconfig, then reads
that call's logs directly with your **local** Modal credentials (profile
`gpu-bridge` by default; override with `MODAL_PROFILE`). It does not read
the operator's Secret, enable paid execution or start a new call. Renew an
expired profile with the `modal token new` command below. Keep the job until
you finish debugging; historical logs also depend on Modal's retention.

Use `--source stdout`, `stderr` or `system`, or omit it for all sources.
`--tail` counts log entries, not lines. `-f` streams new output after the
initial tail for calls that have not finished. Run it once the job has a call ID.
These are container logs, not GPU hardware telemetry. Use `print(..., flush=True)`
for Python progress and let exceptions propagate for tracebacks and failure status.
For the operator's own phase changes, use
`kubectl logs -n gpu-bridge-system deployment/gpu-bridge-controller-manager -f`.

## Modal T4 trial

Start with the [local quick start](../README.md#quick-start). This path uses real credits and needs
`uv`, a Modal workspace with GPU access and a valid payment method.
The operator only accepts paid workloads in `gpu-bridge-trial`, with one
slot. The example sets a 120-second end-to-end deadline. Modal limits the function itself
to 60 seconds, with no configured retries or warm containers.

From the repo root, on a fresh trial namespace:

```sh
kubectl config use-context kind-gpu-bridge
kubectl create namespace gpu-bridge-trial
kubectl -n gpu-bridge-trial apply -f config/logs/access.yaml
kubectl apply -f examples/modal/workload.yaml
kubectl apply -f examples/modal/quota.yaml
(
  cd workloads/modal
  uv run modal token new --profile gpu-bridge --no-activate --expires-in 1h --verify
  uv run modal deploy --profile gpu-bridge benchmark.py
  uv run python install_secret.py
)
for d in gpu-bridge-controller-manager gpu-bridge-log-controller; do
  kubectl -n gpu-bridge-system patch deployment "$d" --type=strategic --patch-file config/modal/enable.yaml
  kubectl -n gpu-bridge-system rollout status deployment/"$d"
done
kubectl create -f examples/modal/job.yaml
kubectl -n gpu-bridge-trial wait --for=condition=Finished gpujob/t4-smoke --timeout=160s
kubectl -n gpu-bridge-trial get gpujob t4-smoke -o yaml
```

`Submitted` means Modal accepted the call, not that CUDA is running. A
successful result reports the device, correctness and CUDA event duration
in microseconds. The difference between `submittedAt` and `finishedAt`
also includes scheduling, startup and polling. A missing call ID after a
crash is recovered from the operator journal when possible. Otherwise the
job stays `Unknown` and the slot stays reserved. See [recovery](#operator-recovery-and-billing).

At [published rates](https://modal.com/pricing), 60 T4 GPU-seconds cost
$0.009 before overhead. The example budgets five cents for one attempt,
including headroom. Paid workloads with a catalog timeout up to 120 seconds
debit five cents; longer ones (up to 360 seconds) debit ten cents in `GPUQuota.status`
by UID. Each month's operator-namespace ledger survives job and quota deletion.
Accepted and ambiguous calls retain their debit even on failure. These are
admission estimates, not a provider-side cap or an invoice.

For a longer live demo, deploy `workloads/modal/progress.py` in place of
`benchmark.py`, register `examples/modal/progress-workload.yaml`, allowlist
`progress-t4-v1` and allocate ten cents of unused budget. Create
`examples/modal/progress-job.yaml` and follow `gpujob-t4-progress` above.
The demo runs a CUDA check every five seconds for three minutes after
startup. The T4 remains allocated between checks.

After the job is terminal, return to fake-only mode and remove the cluster token:

```sh
for d in gpu-bridge-controller-manager gpu-bridge-log-controller; do
  kubectl -n gpu-bridge-system set env deployment/"$d" GPU_BRIDGE_MODAL- MODAL_TOKEN_ID- MODAL_TOKEN_SECRET-
  kubectl -n gpu-bridge-system rollout status deployment/"$d"
done
kubectl -n gpu-bridge-system delete secret modal-credentials
```

## Train MNIST and run local inference

This example uses the [Keras MNIST archive](https://keras.io/api/datasets/mnist/)
only. The trainer learns a 784-128-10 neural network on 60,000 images, evaluates
10,000 held-out digits and exports NumPy weights for CPU inference. No local
GPU or PyTorch installation is needed. The trial allows one T4 and reserves
ten cents per attempt (not a confirmed charge).

Start with the local cluster, `kubectl-gpu` plugin, `uv`/`uvx` and a valid
`gpu-bridge` Modal profile as described above. From the repository root:

```sh
kubectl config use-context kind-gpu-bridge
mkdir -p artifacts/mnist
curl -fsSL https://storage.googleapis.com/tensorflow/tf-keras-datasets/mnist.npz \
  -o artifacts/mnist/mnist.npz
```

For a **fresh** trial, create these resources once. If reusing a trial, keep
the existing quota and its debits; allowlist `mnist-t4-v1` and ensure it has
ten cents available. Skip resources that already exist.

```sh
kubectl create namespace gpu-bridge-trial
kubectl -n gpu-bridge-trial apply -f config/logs/access.yaml
kubectl create -f examples/mnist/quota.yaml
(
  cd workloads/modal
  uv run modal volume create gpu-bridge-mnist-data-v1 --version=2 --profile gpu-bridge
  uv run modal volume create gpu-bridge-mnist-models-v1 --version=2 --profile gpu-bridge
  uv run modal deploy --profile gpu-bridge mnist.py
)
kubectl apply -f examples/mnist/workload.yaml
kubectl gpu dataset push mnist-v1 artifacts/mnist/mnist.npz -n gpu-bridge-trial
kubectl gpu dataset ls -n gpu-bridge-trial
```

The plugin checks SHA-256 before upload and registers a namespaced `GPUDataset`.
The container verifies the read-only archive again. To download a copy, use
`kubectl gpu dataset pull mnist-v1 NEW_FILE -n gpu-bridge-trial`. Repeating
`push` with identical data repairs missing remote bytes. Redeploy the
updated Python app before using training: it must expose `verify_inputs`,
a CPU-only call that checks the archive and requested checkpoint before GPU
submission. CPU time and storage can incur charges even if no GPU runs.

Enable the operator with `install_secret.py` and `config/modal/enable.yaml`
as in the T4 trial above. The following `create` starts paid compute:

```sh
kubectl create -f examples/mnist/job.yaml
kubectl gpu wait mnist-train -n gpu-bridge-trial --timeout 8m
kubectl -n gpu-bridge-trial logs gpujob-mnist-train
kubectl -n gpu-bridge-trial get gpujob mnist-train -o yaml
```

The job accepts `spec.training.datasetRef` and `epochs` (1-5). Use a new job
name for each run. The output volume stores `epoch-N.pt` checkpoints under
the job UID. A successful job also saves `metrics.json` and `model.npz`.
After completion disable paid execution as above. With the local Modal
profile, download to a **new** directory, then predict on the CPU:

```sh
kubectl gpu artifacts pull mnist-train artifacts/mnist/run -n gpu-bridge-trial
uv run --project workloads/modal workloads/modal/infer.py \
  artifacts/mnist/mnist.npz artifacts/mnist/run --index 0
```

Change `--index` to inspect any test image from 0 to 9999. After downloading,
inference works offline with the installed dependencies. Deleting a job or
dataset record does not delete remote files. Keep the UID or pull the
artifacts before deleting the job. Volume storage and egress are subject
to [Modal pricing](https://modal.com/pricing).

## Operator recovery and billing

`kubectl gpu status JOB -n NAMESPACE` prints job status as JSON. `kubectl gpu wait`
returns success only for `Succeeded`. It fails on cancellation, failure, timeout
or replacement of a job with the same name.

For an `Unknown` Modal job, inspect the provider's call history and match the
workspace, deployment, time and job UID before acting. Only an administrator
with permission to update job status should issue a recovery decision.

```sh
uid=$(kubectl -n "$ns" get gpujob "$job" -o jsonpath='{.metadata.uid}')
kubectl gpu recover "$job" -n "$ns" --uid "$uid" --call-id "$verified_call" --reason "$ticket"
```

If the call ID is already known, restore provider access instead. Only when
independent evidence establishes **no execution is active**, use
`--confirmed-stopped` instead of `--call-id`. This records a failed outcome,
not a refund. Neither action calls `Spawn`. Do not strip a job finalizer.

The execution controller maintains a ConfigMap named `gpu-usage-NAMESPACE-YYYY-MM`
in `gpu-bridge-system` for each paid namespace and UTC month. Preserve these
records during upgrades. A billing operator can import a verified whole-cent
total for an existing estimate, including after job deletion:

```sh
kubectl gpu reconcile-cost "$uid" -n "$ns" --month "$month" --cents "$cents" --reason "$reference"
```

This requires write access to the operator ledger and current quota status.
It is manual reconciliation, not automated invoice attribution. Never treat
missing charges as zero. A single ConfigMap has a 1 MiB limit; back up and
move the ledger to a durable external store before high-volume use.

See [controller design](design.md) for lifecycle, failure handling,
access boundaries and open questions.

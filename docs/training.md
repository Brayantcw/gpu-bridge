# Reviewed Python training on Modal

Operators review Python source **and the exact data**. They deploy and register
a version, then allowlist it in the namespace quota. A GPUJob selects an approved
workload and dataset, target epoch count, optional string parameters and a
prior job name. It cannot supply Python, dependencies, URLs, volume paths,
commands or a checkpoint path. This is trusted code execution, **not a sandbox**.

<img src="diagrams/training.svg" width="510" alt="Upload the dataset and deploy reviewed code once. Each job verifies inputs on CPU before T4 training, then saves artifacts for local inference or a later run.">

The dataset stays on a read-only Modal volume. Each run writes to its own
directory on the output volume. Resuming creates a new job; it does not
overwrite the original checkpoints.

## 1. Prepare a release offline

From the root of a trusted checkout with the current `kubectl-gpu` plugin
and Python 3.11+ on PATH, review [the example](../examples/training/regression/__init__.py)
and [its data](../examples/training/pairs.csv). Use new, approved, dedicated
Modal volume names. The example uses macOS `shasum` (`sha256sum` on Linux).

```sh
data=examples/training/pairs.csv
sha=$(shasum -a 256 "$data" | awk '{print $1}')
mkdir -p artifacts
kubectl gpu workload package examples/training/regression artifacts/regression-v1 \
  --name regression-v1 --data-volume regression-data-v1 \
  --model-volume regression-models-v1 --dataset-sha256 "$sha" \
  --parameter learning_rate
cat artifacts/regression-v1/workload.json
```

This runs `workloads/modal/package_training.py`, not the input package. It
parses a flat directory of lowercase Python modules (`__init__.py` must
define `fit`), rejecting symlinks, subdirectories, caches and all other files.
It creates a new deployment directory containing the reviewed package, shared
runtime, Modal `app.py` and a draft cluster-scoped `GPUWorkload`. No credentials,
cluster or network are used. The deterministic package SHA-256 covers the app
template, runtime, source hashes, name and policy, not the built image or the
eventual Modal version. Keep reviewed bundles immutable; a digest isn't a
signature. Rebuild and compare against the reviewed checkout before deploying.
Use a new `-vN` name for changes.

## 2. Operator: deploy and register (billable)

Only proceed with authorized credentials and budget. Follow the
[Modal trial prerequisites](guide.md#modal-t4-trial) for the updated CRDs,
controller, namespace, identity, Modal profile, quota and paid execution switch.
Use the same Modal workspace/environment throughout. Restrict deployment,
GPUWorkload creation and volume writes to trusted operators. Separate volumes
and credentials across trust boundaries: a function can see **all** of its
mounted volumes, not just a job directory. Never put credentials in a package,
dataset or parameter.

```sh
export MODAL_PROFILE=gpu-bridge
uvx --from modal==1.7.1 modal volume create regression-data-v1 --version=2 --profile gpu-bridge
uvx --from modal==1.7.1 modal volume create regression-models-v1 --version=2 --profile gpu-bridge
(
  cd artifacts/regression-v1
  uvx --from modal==1.7.1 modal deploy --profile gpu-bridge app.py
  app=$(python3 -c 'import json; print(json.load(open("workload.json"))["spec"]["modal"]["app"])')
  uvx --from modal==1.7.1 modal app history "$app" --profile gpu-bridge
)
```

Verify the deployed revision in app history. **Set `spec.modal.version` in
`artifacts/regression-v1/workload.json` to that positive integer** (`v3` → `3`).
This is not the `-v1` catalog suffix. Review the final app, policy and hashes;
never register an unpinned draft.

```sh
ns=gpu-bridge-trial
kubectl create -f artifacts/regression-v1/workload.json
kubectl gpu dataset push pairs-v1 "$data" --volume regression-data-v1 --sha256 "$sha" -n "$ns"
kubectl gpu dataset ls -n "$ns"
kubectl gpu dataset pull pairs-v1 artifacts/pairs.csv --volume regression-data-v1 -n "$ns"
cmp "$data" artifacts/pairs.csv
```

`--volume` explicitly selects an operator-approved volume; it grants no
permissions. The plugin uses local `uvx` and the local Modal profile, **not**
the controller's identity. Upload precedes registration and may leave an
unreferenced file on failure. Keep the input unchanged during upload. Only
one regular file is supported, stored at `/<sha256><last-extension>`. The
plugin computes the digest and optionally checks `--sha256` before upload;
training and pulls always verify it. Reuse of a registered name with different
data fails. Repeating a matching upload repairs missing remote data. Volume
and digest must match the workload policy at admission. The reviewed app
includes a CPU-only `verify_inputs` function that rechecks data and checkpoint
contents before GPU launch. Keep that function and `train` on the same pinned
release. The CPU check can incur costs even when no GPU runs.
Without `--volume`, push and pull retain the pinned public MNIST path.

## 3. Train, verify and resume

To enable native logs and GPU telemetry, add the reviewed Modal app name
and `train` function to the log controller's `GPU_BRIDGE_LOG_TARGETS` map
after classifying the workload output (see [identity policy](identity.md)).
An operator must add `regression-v1` to the existing `default` GPUQuota's
`spec.allowedWorkloads` and ensure enough remaining budget and one free slot.
Preserve the quota's debits and existing approvals. Each job can incur charges.

```sh
kubectl create -f examples/training/job.yaml
kubectl gpu wait regression-first -n "$ns" --timeout 8m
kubectl -n "$ns" get gpujob regression-first -o yaml
kubectl gpu artifacts pull regression-first artifacts/first -n "$ns"
cat artifacts/first/metrics.json
kubectl create -f examples/training/resume.yaml
kubectl gpu wait regression-next -n "$ns" --timeout 8m
kubectl gpu artifacts pull regression-next artifacts/next -n "$ns"
```

`Finished` does not imply success. Only `Succeeded` with trusted result
metadata is downloadable. `resumeFrom` names an existing terminal job in the
same namespace; the controller resolves its UID. Keep the original job, dataset,
workload version and output volume. The example restores a completed run's
checkpoint and trains epochs 3–4 under a **new UID**. Use an increased **total**
epoch count (1–5), not additional epochs. A failed resume may still cost money.
Disable paid execution when done. Deleting Kubernetes records does not remove
Modal deployments or volume data; budget for storage and egress and clean up
separately after retaining required artifacts.

### MNIST compatibility

The [original dataset and local inference commands](guide.md#train-mnist-and-run-local-inference)
are unchanged. Resume requires the updated `workloads/modal/mnist.py` and
`training_runtime.py` deployed together **before the initial run**. Do not
assume an existing deployment supports resume. Use the same reviewed release
for both jobs (adjust both example workload refs if using a new catalog name).
After `mnist-train` completes epoch 3, `kubectl create -f examples/training/mnist-resume.yaml`
restores the latest sealed model, Adam state and CUDA RNG and targets epoch 5.
An interrupted run can also resume from a committed `epoch-N.pt` with its
matching SHA-256 sidecar. Missing or corrupt seals fail closed; an incomplete
newer `.pt` without a seal is ignored. Legacy runs have no seals and cannot
resume. Their verified model and metrics reconstructed from job status can
still be pulled for offline `infer.py`; unverified checkpoints are omitted.

## Runtime and artifact contract

* The generated app uses one T4, Python 3.12, Torch 2.7.1 and NumPy 2.2.6.
  Function timeout 240 seconds; job deadline at most 360 seconds. No custom
  image, installer, wheel, distributed execution or arbitrary entrypoint.
* `fit(source, dest, epochs, parameters, previous, commit)` receives a verified
  read-only dataset path, fresh output directory, target epoch count, allowed
  string map, prior verified run directory or `None`, and a volume commit
  callback. Validate parameter **values** and data schema/size in the reviewed
  code. The example accepts a headerless two-column CSV up to 1 MiB and a
  learning rate in `(0, 0.1]`. Never evaluate parameters as code or paths.
  Return `dict(device=..., model="filename")`, optionally `correct` and `samples`.
* Write at most 127 flat regular files with ASCII alphanumeric-leading
  names using letters, digits, `.`, `_`, `-` (200 chars max). The runtime
  owns `metrics.json` and `manifest.json`. It hashes all payloads, writes the
  v1 manifest last and returns model and manifest digests. The plugin checks
  job UID, volume, dataset/package identity, manifest digest, exact file set,
  every digest and main model against status before a same-filesystem rename
  to a new destination. Use a private parent directory with sufficient space.
  Partial results are never published by the plugin. Checkpoint resume trusts
  operator-controlled storage: its checksums detect corruption, not a writer
  able to replace both data and hashes.
* Both trainers sample GPU 0 about every five seconds when `nvidia-smi` works,
  emitting `GPU_BRIDGE_METRICS {"utilization":42,"memoryMiB":512}` to stdout.
  Missing telemetry is nonfatal. No live GPU or deployment is required for
  `cd workloads/modal && python3 -B -m unittest test_training`.

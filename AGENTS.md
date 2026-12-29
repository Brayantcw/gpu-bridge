# GPUBridge developer handoff

GPUBridge runs discrete jobs on remote GPUs, not CUDA pods on virtual nodes.
Keep the [README](README.md) short. Maintain development notes and priorities here.

## Where to work

- `api/v1alpha1`: immutable `GPUJob`, cluster-wide `GPUWorkload`, namespaced
  `GPUQuota` and `GPUDataset`. Use Kubebuilder for new APIs. Keep scaffold
  markers and `PROJECT`; regenerate CRDs, RBAC and DeepCopy code with
  `make manifests generate` rather than editing generated files.
- `internal/controller`: admission serializes reservations per namespace.
  FIFO is the default; `queuePolicy: RoundRobin` rotates workload names.
  Execution workers poll individual jobs independently.
- `internal/provider`: fake and Modal implement `Backend`. Only providers
  guaranteeing idempotent launch and authoritative UID lookup are `Recoverable`.
- `internal/logpod`: a separate controller forwards approved output to a
  CPU-only pod owned by the job. No provider credentials or service account
  token belong in that pod. Job status, not relay status, determines success.
- `cmd/kubectl-gpu`: build with `make kubectl-gpu`, then `export PATH="$PWD/bin:$PATH"`.
  `kubectl gpu wait JOB -n NS` succeeds only for `Succeeded`; `Finished=True`
  also includes failed jobs. Direct logs and file transfers use local Modal credentials.

## Development loop

Use Go 1.26, Docker and kind. Start with the [free demo](README.md#try-it-locally).
`config/samples` registers the fake workload; `examples/` contains jobs and quotas.
The fake provider persists calls in ConfigMaps and simulates a five-second stop delay.

```sh
make test
make lint
python3 -m unittest discover -s workloads/modal -p 'test_*.py'
```

Run `make test-e2e` only with an isolated kubeconfig and disposable
`gpu-bridge-test-e2e` kind cluster. It installs and removes cluster resources.
Check `git status` afterward: `make deploy` edits the manager image in place.
Keep generated packages, datasets, weights and credentials out of Git.

## Operating boundaries

- **Paid execution is opt-in.** Do not enable it or increase budgets without
  approval. `examples/modal`, `examples/mnist` and `examples/training` use one
  T4. The demo targets `gpu-bridge-trial`. Deploy the matching Python app first.
  `config/modal/enable.yaml` is a demo patch for both deployments. After runs
  drain, remove `GPU_BRIDGE_MODAL`, `MODAL_TOKEN_ID` and `MODAL_TOKEN_SECRET`
  from both deployments, wait for rollout and delete the demo Secret.
- **Never retry an uncertain paid submission.** Persist `Submitting` before
  launch. Journal the returned call ID and retry only the status write.
  Keep capacity reserved until termination is confirmed, even on deletion.
  For `Unknown`, verify the call in Modal before using `kubectl gpu recover --help`.
  Never remove a finalizer to clear a stuck job.
- **Costs are estimates.** Preserve monthly `gpu-usage-<namespace>-<YYYY-MM>`
  ConfigMaps in the operator namespace. `kubectl gpu reconcile-cost` records
  verified charges manually. Quota estimates are not provider spending caps.
- **Training:** `kubectl gpu workload package --help` prepares reviewed Python
  source without deploying it. Pin `spec.modal.version`, approve data and output
  volumes separately, and allowlist the workload. The CPU preflight checks input
  digests before GPU launch. `resumeFrom` names a prior job in the same namespace.
  Pull verified artifacts before deleting the job; remote files persist separately.
- **Shared clusters:** `config/production` is a template, not a turnkey install.
  Replace example egress addresses, IdP groups, image references and secrets.
  Use separate execution and log-reader identities, an enforcing CNI and
  admission policies. Review existing bindings; applying an overlay does not
  revoke old grants. Do not forward sensitive data to logs.
- **Monitoring:** `config/prometheus` needs Prometheus Operator and scraper RBAC.
  Replace demo TLS verification settings with trusted CAs and service DNS names.
  Import `config/grafana/gpu-bridge.json`. Missing GPU samples are not zero usage.

## Roadmap

1. Verify packaged training, checkpoint resume and telemetry end to end on a
   budgeted T4 run. The original MNIST demo reached 95.25% on 10,000 test digits;
   the newer packaging and recovery paths were exercised offline.
2. Automate provider billing reconciliation and preserve usage beyond the
   ConfigMap size limit. Add trustworthy submitter attribution and retention rules.
3. Load-test admission across namespaces, reduce full job listings, and measure
   remote queue time separately from startup and execution.

## Visual assets

Keep the standalone mascot (`assets/gpu-bridge.svg`) and README banner
(`assets/gpu-banner.svg`) visually consistent. `docs/diagrams/` contains RustyDraw sources
and previews using [Kubernetes icons](https://github.com/kubernetes/community/tree/master/icons)
(Apache-2.0). With the Kubernetes pack installed, run `python3 docs/diagrams/render.py`
using `RUSTYDRAW_BIN` and optionally `RUSTYDRAW_K8S`. Regeneration overwrites
manual layout edits; export edited `.rdraw` files from RustyDraw instead.

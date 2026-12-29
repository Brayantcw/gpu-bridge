# Controller design

## One request, one remote execution

Start with independent, single-GPU jobs. Do not create a placeholder pod
that pretends to own a GPU. The controller watches namespaced `GPUJob`
resources and writes to their status subresource.

| Phase | Meaning |
| --- | --- |
| Pending | Waiting for policy checks or capacity. Report the reason. |
| Reserved | Capacity and workload snapshot are durable; no GPU request sent yet. |
| Submitting | Capacity is reserved. A remote call may already exist. |
| Submitted | The provider returned a call ID. Execution may still be queued. |
| Running | The workload has reported that it started. |
| Succeeded / Failed | The provider confirmed a terminal result. |
| Cancelling | Cancellation requested; keep the reservation until confirmed. |
| Unknown | The controller cannot establish remote state. Do not resubmit. |

Store the job UID, resolved workload version, provider call ID, timestamps
and conditions in status. Keep large results and raw logs out of the
Kubernetes API. Make the job spec immutable; use a new job for a new run.

### Reconciliation rules

1. Check the namespace's `default` quota and the operator-managed workload
   catalog. Reject unknown workloads, missing policy and invalid timeouts.
2. Add a finalizer before creating external resources. Reserve capacity by
   job UID using an optimistic concurrency check on the quota object.
   Repeating the reservation for the same UID must be a no-op.
3. Record `Submitting` before contacting the provider. Persist the returned
   call ID immediately. On subsequent reconciliations, look up that call
   rather than launching another one.
4. Poll with backoff. A poll timeout means the result is not available yet;
   it is not a failed job. Do not infer a running GPU from a call ID alone.
5. On deletion or expiry, request cancellation and check the actual outcome.
   Release capacity once, record usage and remove the finalizer after
   confirmation. Reconcile abandoned reservations after a restart.

Admission is event-driven and serial per namespace, with four workers. Execution
uses a distinct eight-worker queue keyed by individual jobs. Provider polling
does not require listing other jobs. The scheduler still lists the namespace
on admission events, including retained history. `provider.Backend` defines
launch, poll and cancel; `Recoverable` adds authoritative UID lookup and cleanup.
The fake backend supports both. The Modal backend verifies training inputs
using a separate CPU function before recording GPU submission intent.

**Crash window:** a remote submission can succeed before the controller
saves its ID. A Kubernetes UID alone cannot guarantee exactly-once execution.
The controller journals known Modal IDs separately and retries status conflicts
against the same UID. If both writes are lost, mark the
job `Unknown`, keep its reservation and require reconciliation rather than
risk paying for a duplicate.

## What the tenant controls

The tenant can create, read and delete jobs in its own namespace. Only the
platform team can edit quotas, catalog entries and provider configuration.
Only the controller and designated recovery/billing operators write status.
The provider credentials stay in the
controller namespace, never in a job spec or a tenant pod.

The catalog uses cluster-scoped `GPUWorkload` resources. Job admission
copies the immutable workload spec into status, so deletion of a catalog
entry does not redirect an active execution. The operator only needs `get`
on this resource. `matmul-a10-v1` is
fake-only. `matmul-t4-v1` resolves to the Modal app `gpu-bridge-t4-v1`,
function `benchmark`, one T4, no arguments and a maximum function runtime
of 60 seconds. The controller allows 120 seconds including startup. GPU type is
configured on the deployed function. A field on a Kubernetes object cannot
change that hardware assignment.

The native relay uses a separate controller with eight workers. In enrolled
namespaces it creates a CPU-only pod owned by the job and writes framed
stdout/stderr to stdin through the Kubernetes attach API. The pod never
represents GPU capacity. It has no Modal or Kubernetes credentials. Grant
`pods/log` only to users allowed to read the namespace's execution output.
Log retrieval failures cannot launch or cancel an execution.

`kubectl gpu logs` resolves the saved Modal call ID without consulting the
catalog. This operator-facing plugin requires both Kubernetes job read access
and independent local Modal access; Kubernetes RBAC does not scope the user's
Modal token. Neither path stores raw logs in CRD status. The controller logs phase
changes with the job name and call ID, not the workload's traceback.

## Cost and capacity

`maxConcurrentGPUs` limits outstanding reservations, including jobs still
queued remotely. Count devices, not just jobs. Start with FIFO per namespace.
This does not guarantee fairness across namespaces sharing a provider limit.

The sample monthly allowance is 500 US cents, not a provider spending cap.
Before enabling paid runs, reserve estimated cost using a configured rate,
GPU count, runtime limit and allowance for overhead. Account for CPU, memory,
cold starts and idle time separately where billed. Keep an audit record
after job deletion; deleting a job must not reset the monthly total.
Report estimates separately from confirmed charges. If pricing or billing
data is missing, do not silently report zero cost.

## Tests before the first paid run

- Race two submissions for one slot; only one reservation succeeds.
- Restart after submission but before saving the call ID. Recover the
  original execution or stop in `Unknown` without submitting again.
- Delete a queued job, then delete a running job. Verify capacity is not
  released early or twice, even if completion races with cancellation.
- Reject an unapproved workload and a request above the runtime limit
  without contacting the provider.
- Check that one tenant cannot read another tenant's jobs or change quotas.
- Exercise the budget boundary with fake rates and a simulated month rollover.

## Modal integration

The [Modal Go SDK](https://modal.com/docs/guide/sdk-javascript-go) looks up a
[deployed function and spawns a call](https://modal.com/docs/guide/trigger-deployed-functions).
Only the reconcile that writes `Submitting` can launch it. Later reconciles
use `FromID` and a nonblocking `Get`. The SDK does not expose a submission
key for `Spawn`. An uncertain submission without an ID requires manual
reconciliation. Unlike the fake provider, it cannot recover a call by UID.

The trial multiplies two 2048-square matrices of ones, synchronizes CUDA
and returns the device name, elapsed compute time and a correctness check.
Record end-to-end latency separately from GPU execution time. Do not
interpret allocated GPU seconds as measured utilization.

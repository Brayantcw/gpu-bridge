# GPUBridge identities and log policy

## Isolated demo

Use a fresh test cluster with the `gpu-bridge:dev` image loaded on its nodes.
This profile watches all namespaces and requires **no provider credentials**.
Run from the repository root:

```sh
kubectl kustomize config/default | sed 's|controller:latest|gpu-bridge:dev|g' | kubectl apply -f -
for d in gpu-bridge-controller-manager gpu-bridge-log-controller; do
  kubectl -n gpu-bridge-system rollout status deployment/"$d"
done
kubectl create namespace team-research
kubectl -n team-research apply -f config/logs/access.yaml
kubectl apply -f config/samples/bridge_v1alpha1_gpuworkload.yaml
kubectl apply -f examples/quota.yaml
kubectl apply -f examples/job.yaml
# Once the relay pod starts:
kubectl -n team-research logs -f gpujob-matmul-smoke
```

`config/logs/access.yaml` enrolls one namespace, not a user. Omit it for
jobs without native logs. To delegate tenant access, review the IdP groups
in `config/tenants/bindings.yaml`, then run
`kubectl -n team-research apply -k config/tenants`. Use different groups
for each tenant. A namespace is a shared trust boundary, not a per-user one.

**Optional Modal demo only:** after separately arranging the demo
`modal-credentials` Secret in `gpu-bridge-system`, enable **both** deployments
for the reviewed sample targets. This shares a provider identity and may
enable paid execution; it is not the production configuration.

```sh
for d in gpu-bridge-controller-manager gpu-bridge-log-controller; do
  kubectl -n gpu-bridge-system patch deployment "$d" --type=strategic --patch-file config/modal/enable.yaml
  kubectl -n gpu-bridge-system rollout status deployment/"$d"
done
kubectl -n gpu-bridge-trial apply -f config/logs/access.yaml
```

The trial namespace must already exist. To disable after active executions
and finalizers drain, run `kubectl -n gpu-bridge-system set env deployment/NAME
GPU_BRIDGE_MODAL- MODAL_TOKEN_ID- MODAL_TOKEN_SECRET-` for **each** deployment,
verify both rollouts, and revoke the demo credential.

## Who can do what

* `gpu-bridge-controller-manager` reconciles jobs and quotas, reads the
  catalog and datasets, and owns execution credentials. Only this controller
  can write job/quota status. Its system-namespace ConfigMap role supports
  the monthly ledger (get/create/update) and fake execution cleanup (also
  delete). Keep unrelated configuration out of this namespace. No pod access.
* `gpu-bridge-log-controller` runs `--log-controller` with a different
  service account and Lease. It reads jobs but cannot write status, access
  the ledger, or submit via the job controller. Only enrolled namespaces grant
  pod get/create and attach. The two managers have separate HTTPS metrics
  Services on 8443 and can perform TokenReview/SubjectAccessReview, not read
  Secrets. Grant metrics read access only to trusted scrapers; use verified
  TLS certificates covering each Service DNS name.
* `gpu-bridge-log-relay` is an unbound tenant service account. Its restricted
  pod receives framed logs over stdin through Kubernetes attach. No token,
  credentials, volumes, service links, or network connections are needed.
  The controller checks job UID/ownership, labels, protocol, account, command
  and approved image before attachment. Keep tenant namespaces free of
  unrelated pods and Secrets: pod creation and attach are powerful grants;
  RBAC cannot filter them or `pods/log` by label. Never grant tenants pod
  creation, mutation, exec, attach, impersonation, RBAC or status writes.
* Submitters can submit, inspect and cancel **any job in their namespace**.
  They do not get pod logs. Log readers can get pods and their logs across
  that namespace. Trusted platform provisioners register reviewed datasets
  and set quotas; only dedicated catalog publishers should publish approved
  versioned workloads. Neither role needs raw provider credentials or tenant
  job status writes. Protect these groups, namespace labels, workload
  deployment pipelines and admission policies with separate administrator
  approval. Kubernetes permissions are additive; audit inherited grants.

## Production template

Use a fresh dedicated installation, Kubernetes 1.30+ with validating admission
policies enabled, and a NetworkPolicy-enforcing CNI. `config/production`
creates **relay-only** `team-research` and a restricted `gpu-bridge-system`.
It replaces cluster-wide job bindings with tenant RoleBindings and scopes
both informer caches. A cluster-level catalog `get` remains necessary.

1. Review all four group names. For additional dedicated tenants copy
   `config/production/tenant`, give each a unique namespace and group
   bindings, include it as a resource and add its namespace to the
   comma-separated `--tenant-namespaces` list on both deployments. Namespace
   labels enforce restricted pod security and the relay creation policy.
   Do not enroll the operator namespace. **This list also permits paid jobs**
   subject to provider enablement, quota, budget and catalog checks. With no
   list the demo watches all namespaces but only `gpu-bridge-trial` is eligible.
   The scoped deployment disables the fake backend and removes ConfigMap
   deletion from the execution identity. It still needs get/create/update
   for monthly ledgers in the operator namespace.
2. Replace the non-routable example addresses in `config/production/egress.yaml`
   with your actual API endpoint(s) and approved transparent provider gateway.
   Match DNS selectors and pre/post-DNAT ports to your CNI. Arrange routing
   and enforce provider host/port, TLS and workspace restrictions at the
   gateway or with an FQDN-aware CNI; a NetworkPolicy does not route traffic,
   authenticate a domain or constrain remote Python. Do not allow general
   internet egress. Verify DNS, API, provider and negative reachability tests
   before use. Only trusted scraper namespaces should carry `metrics=enabled`.
3. Have a secret manager provision **different** Secrets `gpu-bridge-execution`
   and `gpu-bridge-log-reader` in `gpu-bridge-system` (create the namespace
   first if needed). Both use keys `MODAL_TOKEN_ID` and `MODAL_TOKEN_SECRET`.
   Restrict the former to approved executions and the latter to reading logs
   of the relevant calls. Separate tokens are not proof of provider-side
   authorization. If read-only scope is unavailable, remove the log deployment's
   Modal env entries in `credentials.yaml` and leave its target map empty.
   Never substitute execution, publisher, dataset uploader or personal tokens.
4. Set `IMG` to a verified immutable registry reference **including its
   digest**, then render, review and install. Substitution covers both
   managers, relay image and admission check. The template enables Modal;
   do not apply quotas/catalog entries until controls are verified.

```sh
: "${IMG:?set IMG to your signed registry image@sha256:digest}"
kubectl kustomize config/production | sed "s|controller:latest|$IMG|g" | kubectl apply -f -
for d in gpu-bridge-controller-manager gpu-bridge-log-controller; do
  kubectl -n gpu-bridge-system rollout status deployment/"$d"
done
```

The overlay is not an in-place revocation mechanism. Applying it over the
demo **does not delete** `gpu-bridge-manager-rolebinding` or
`gpu-bridge-log-watch` ClusterRoleBindings, old tenant bindings or demo
credentials. Drain and remove superseded grants and secrets before reuse.
Check admission policy status, verify that only the log controller can create
the exact approved relay, and test effective permissions for each identity.

For every production Modal workload, **pin `spec.modal.version` to the
positive integer release number of the reviewed deployed app**, not a
floating latest, Git tag, image tag or the workload's name suffix. For
example, use `version: 17` only after verifying release 17, its exact app
and function, package digest, data permissions, hardware and timeout.
Publish a new immutable GPUWorkload name per release; never delete and reuse
an approved name. Have the provisioner add only that name to the tenant's
`default` GPUQuota `spec.allowedWorkloads` with an explicit concurrency and
monthly spend limit. Retain older releases until their calls drain. A quota
is not a provider billing cap; configure independent provider limits.

## Output policy and upgrades

* `GPU_BRIDGE_LOG_TARGETS` is an exact JSON app-to-function allowlist on the
  log controller, e.g. `{"gpu-bridge-progress-v1":["progress"]}`. Production
  starts with `{}`. Demo permits only the three reviewed samples; fake jobs
  emit lifecycle messages. Approval must cover every deployed version at a
  target; use unique app names and restrict redeployments. Review code,
  errors, training inputs, artifacts and stdout/stderr before enabling any
  target. Never print credentials, source, private examples or identifiers.
  Output is **not redacted**. Only stdout is considered for telemetry.
* Set `spec.disableLogRelay: true` on a new immutable workload for sensitive
  jobs. The admitted snapshot wins even during replay. Without a snapshot
  the relay refuses output. This switch does not disable provider logging,
  independent provider CLI access, or erase existing logs. Removing a target
  and rolling the log controller stops new reads, not existing copies.
* Completed pods are not reattached. A two-minute completion window lets
  short jobs finish streaming; older jobs require the explicit annotation
  `bridge.brayanto.dev/replay-logs=true` and still pass policy. Replay cannot
  restart a terminated pod; an administrator must first arrange retention
  and remove the old pod if recreation is required. Remove the annotation
  afterward. Reconnects can repeat or miss output; this is not an audit log.
* Upgrading only the job manager leaves active streams alone. When changing
  the relay release, put the previous exact trusted image reference(s) in
  `GPU_BRIDGE_PREVIOUS_LOG_IMAGES` (comma-separated) on the log deployment
  **in the same rollout**, then remove after old pods drain. Keep the
  `/manager log-pod` v1 framing and container name `logs`. Pre-split relays
  without the protocol annotation use the default account with token mounting
  disabled. On migration reapply `config/logs/access.yaml` in every enrolled
  namespace to replace the old manager binding and create the relay account.

## Rotation and retention

Use projected short-lived Kubernetes tokens and encryption at rest for
Secrets and backups. Rotate provider identities independently: issue a
replacement with equivalent minimal rights, update only the corresponding
Secret, restart that deployment (environment values are not live), verify
health and access to in-flight calls, then revoke the old identity. Audit
rotations and review anomalous access; on exposure revoke immediately,
stop affected relays and reconcile outstanding jobs before resuming.

Assign an owner, classification, region, expiry and deletion procedure to
each dataset, model, provider call, log sink, metric, ledger and backup.
Validate provenance, checksums, consent and residency before transfer.
Separate read-only input volumes from per-tenant artifact volumes; restrict
remote runtime credentials and outbound destinations independently. Configure
bounded kubelet rotation, pod cleanup, provider and collector retention;
exclude sensitive workloads from collection. Job deletion garbage-collects
owned pods but not external logs, backups, volumes or billing records. Retain
the monthly ledger through reconciliation and applicable audit periods,
then purge according to policy; verify deletion across every copy.

# GPU Bridge monitoring

## Deploy and verify

Use the Prometheus Operator (`ServiceMonitor` and `PrometheusRule` CRDs), Prometheus
and Grafana. Install the bridge first. The two controller-runtime processes expose
authenticated HTTPS `/metrics` independently on port `8443` (`--metrics-bind-address=:8443`).
The scheduler publishes scheduling and ledger metrics. The log controller publishes
GPU samples; running only the scheduler will **not** produce GPU readings.

1. Check that both metrics Services in `gpu-bridge-system` have a port named `https`,
   label `app.kubernetes.io/name=gpu-bridge` and distinct `control-plane` values
   `controller-manager` and `log-controller`. Permit ingress from Prometheus on TCP
   8443 to both controllers. Each controller needs TokenReview and SubjectAccessReview
   permissions for its own metrics endpoint.
2. Grant the **Prometheus scraper** service account access to the `/metrics` non-resource
   URL. Example for a scraper named `prometheus` in `monitoring`:

   ```sh
   kubectl create clusterrolebinding gpu-bridge-prometheus \
     --clusterrole=gpu-bridge-metrics-reader --serviceaccount=monitoring:prometheus
   ```

   This role grants GET on `/metrics` cluster-wide. Do not grant the scraper the
   execution or log controller roles.
3. Review `kubectl kustomize config/prometheus`. Configure Prometheus to select both
   monitors and rules in `gpu-bridge-system` (`app.kubernetes.io/name=gpu-bridge`).
   Add any chart-specific release labels in your overlay. Apply the overlay or, for
   an isolated demo only, `kubectl apply -k config/prometheus`. Do not install the
   monitors twice if already included via `config/default`.
4. Check both targets are **UP** and the `gpu-bridge` rule group is loaded. Route
   alerts through Alertmanager. Rules cover a 15-minute backlog, a 5-minute unknown
   execution, repeated failures and 80% of a positive admission allowance.
5. In Grafana, **Dashboards → New → Import**, upload
   [`gpu-bridge.json`](../config/grafana/gpu-bridge.json) and select Prometheus.
   After creating a quota and running a job, compare `gpu_bridge_gpu_reservations`
   with quota status and inspect `gpu_bridge_completion_seconds_count`.
   Use a short scrape interval (e.g. 5s) to see short-lived GPU samples.

**TLS:** the demo monitors skip server verification for ephemeral self-signed
certificates. This can expose scraper tokens to an impersonator. Before production,
mount trusted serving certificates on each controller (`--metrics-cert-path`),
set each monitor's `tlsConfig.insecureSkipVerify: false`, supply the CA via
`tlsConfig.ca.configMap` and set `tlsConfig.serverName` to the corresponding
Service DNS SAN, e.g. `gpu-bridge-log-controller-metrics-service.gpu-bridge-system.svc`.
Use separate serving keys; the scraper only needs the CA, not a server key.
If the Operator blocks `bearerTokenFile`, use its supported `authorization.credentials`
Secret reference with a rotated scraper token instead.

## Interpreting the series

The metrics below use prefix `gpu_bridge_` and label `bridge_namespace` (not the
scraper's Kubernetes `namespace`). No job name, UID, log text, provider call ID or
free-form failure reason is exported. Use a single active writer per controller
per namespace; the dashboard takes `max` across replicas for gauges, not a sum.

* `queue_depth` counts undeleted waiting jobs; `unknown_jobs` counts uncertain
  executions, which may still be running. `gpu_reservations` and `gpu_capacity`
  come from quota status and spec. A reservation is not proof of GPU utilization.
* `queue_seconds` measures creation to `Submitting` (submission intent after
  reservation), not provider queue or cold start. Missing timestamps are skipped.
  `completion_seconds` measures creation to `finishedAt` for success, failure or
  cancellation, including queue time. `failures_total` includes admission denials.
  Histograms and counters restart with the process and are not replayed; events
  before a first scrape or during downtime may be missed. Consult job status for details.
* `estimated_usd_cents` sums `status.debitsUSDCents` in the quota's recorded
  `budgetMonth`, even after jobs are deleted. `budget_usd_cents` is a monthly
  **admission allowance**, not a provider spending cap. The ledger may roll over
  only on subsequent admission. Never sum these gauges over reconciles or time.
* `confirmed_usd_cents` is a **subtotal** of known `status.confirmedUSDCents`
  entries only. No entries means no series; an explicit charge of zero is valid.
  `unconfirmed_jobs` counts estimated UIDs lacking a charge. Estimates and charges
  overlap: never add them. `accounted_usd_cents` uses the confirmed amount in place
  of each matching estimate for the admission alert. Demo estimates, simulated charges and fake executions
  are not invoices. These metrics do not fetch provider bills. Require verified
  provider accounting for actual costs, including applicable CPU, memory, startup,
  idle and storage charges; enforce real limits with the provider.
* The relay accepts stdout lines such as
  `GPU_BRIDGE_METRICS {"utilization":65,"memoryMiB":2048}`. Both numbers are
  required, with ranges 0–100 percent and 0–1,048,576 MiB, and a maximum 1 KiB JSON
  payload. For each reporting job only the latest valid sample contributes to
  `gpu_utilization_percent` (mean), `gpu_memory_bytes` (sum) and `gpu_reporting_jobs`
  (count). Samples expire two minutes after receipt or on stream closure. Missing
  samples are absent, not idle GPUs. Replayed logs can be delayed; short streams may
  end between scrapes. Self-reported telemetry is diagnostic, not trusted billing data.

## Controller integration

Import `internal/observability` to register with controller-runtime. Call `Snapshot`
after a complete namespace reconciliation, including empty lists and nil quotas on
deletion; it replaces gauges from authoritative state after restart. Call `Transition`
only after persisting a phase change, never during relist. In the independent log
relay, call `ObserveLog(namespace, uid, message)` once per stdout line and defer
`EndLog(namespace, uid)` on every stream exit.

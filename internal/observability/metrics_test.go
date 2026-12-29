package observability

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

func scrape(t *testing.T, namespace string) map[string]float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, family := range families {
		name, ok := strings.CutPrefix(family.GetName(), "gpu_bridge_")
		if !ok {
			continue
		}
		for _, m := range family.Metric {
			if len(m.Label) != 1 || m.Label[0].GetName() != "bridge_namespace" {
				t.Fatalf("unexpected labels: %v", m.Label)
			}
			if m.Label[0].GetValue() != namespace {
				continue
			}
			switch {
			case m.Gauge != nil:
				out[name] = m.Gauge.GetValue()
			case m.Counter != nil:
				out[name] = m.Counter.GetValue()
			case m.Histogram != nil:
				out[name+"_count"] = float64(m.Histogram.GetSampleCount())
				out[name+"_sum"] = m.Histogram.GetSampleSum()
			}
		}
	}
	return out
}

func TestSnapshotReplacesQuotaAndDistinguishesUnknownFromZero(t *testing.T) {
	const ns = "ledger"
	q := &api.GPUQuota{Status: api.GPUQuotaStatus{
		Reservations:   map[string]string{"a": "run"},
		DebitsUSDCents: map[string]int64{"a": 5, "deleted": 10},
	}}
	jobs := []api.GPUJob{{Status: api.GPUJobStatus{Phase: "Pending"}}, {Status: api.GPUJobStatus{Phase: "Unknown"}}}
	for range 2 {
		Snapshot(ns, jobs, q)
	}
	got := scrape(t, ns)
	if _, ok := got["confirmed_usd_cents"]; ok || got["estimated_usd_cents"] != 15 ||
		got["gpu_reservations"] != 1 || got["queue_depth"] != 1 || got["unknown_jobs"] != 1 || got["unconfirmed_jobs"] != 2 {
		t.Fatal(got)
	}
	q.Status.ConfirmedUSDCents = map[string]int64{"deleted": 0}
	Snapshot(ns, nil, q)
	got = scrape(t, ns)
	if cents, ok := got["confirmed_usd_cents"]; !ok || cents != 0 || got["unconfirmed_jobs"] != 1 ||
		got["queue_depth"] != 0 || got["accounted_usd_cents"] != 5 {
		t.Fatal(got)
	}
	q.Status.ConfirmedUSDCents["a"] = 3
	Snapshot(ns, nil, q)
	if got := scrape(t, ns); got["confirmed_usd_cents"] != 3 || got["estimated_usd_cents"] != 15 {
		t.Fatal(got)
	}
	Snapshot(ns, jobs, nil)
	if got := scrape(t, ns); got["queue_depth"] != 1 || got["estimated_usd_cents"] != 0 || got["confirmed_usd_cents"] != 0 {
		t.Fatal(got)
	}
	Snapshot(ns, nil, nil)
	if _, ok := scrape(t, ns)["queue_depth"]; ok {
		t.Fatal("removed namespace still exported")
	}
}

func TestTransitionsNotReplayedBySnapshots(t *testing.T) {
	const ns = "events"
	before := scrape(t, ns)
	j := api.GPUJob{}
	j.Namespace = ns
	j.CreationTimestamp = metav1.NewTime(time.Unix(100, 0))
	submitted := metav1.NewTime(time.Unix(105, 0))
	j.Status = api.GPUJobStatus{Phase: "Submitting", SubmittedAt: &submitted}
	Transition(&j)
	finished := metav1.NewTime(time.Unix(140, 0))
	j.Status.Phase, j.Status.FinishedAt = "Failed", &finished
	Transition(&j)
	for range 2 {
		Snapshot(ns, []api.GPUJob{j}, nil)
	}
	got := scrape(t, ns)
	for k, want := range map[string]float64{
		"failures_total": 1, "queue_seconds_count": 1, "queue_seconds_sum": 5,
		"completion_seconds_count": 1, "completion_seconds_sum": 40,
	} {
		if got[k]-before[k] != want {
			t.Fatalf("%s: %v", k, got)
		}
	}
	Snapshot(ns, nil, nil)
}

func TestLogReadingsReplaceExpireAndWithdraw(t *testing.T) {
	const ns = "relay"
	const marker = "GPU_BRIDGE_METRICS "
	ObserveLog(ns, "a", marker+`{"utilization":100,"memoryMiB":44}`)
	ObserveLog(ns, "a", marker+`{"utilization":60,"memoryMiB":2}`)
	ObserveLog(ns, "b", marker+`{"utilization":0,"memoryMiB":0}`)
	for _, bad := range []string{
		`{"utilization":101,"memoryMiB":3}`, `{"utilization":-1,"memoryMiB":3}`,
		`{"utilization":5,"memoryMiB":-2}`, `{"utilization":5,"memoryMiB":1048577}`,
		`{"utilization":null,"memoryMiB":5}`, `{"utilization":10}`, `{"utilization":8,"memoryMiB":3} extra`,
	} {
		ObserveLog(ns, "a", marker+bad)
	}
	ObserveLog(ns, "c", `{"utilization":55,"memoryMiB":5}`)
	if got := scrape(t, ns); got["gpu_reporting_jobs"] != 2 || got["gpu_utilization_percent"] != 30 ||
		got["gpu_memory_bytes"] != 2<<20 {
		t.Fatal(got)
	}
	EndLog(ns, "a")
	if v, ok := scrape(t, ns)["gpu_utilization_percent"]; !ok || v != 0 {
		t.Fatal("lost real zero")
	}
	EndLog(ns, "b")
	if got := scrape(t, ns); len(got) != 0 {
		t.Fatal(got)
	}
	samples := map[string]reading{"stale": {at: time.Now().Add(-3 * time.Minute)}}
	if aggregate(samples, time.Now()) != nil || len(samples) != 0 {
		t.Fatal("stale sample not expired")
	}
}

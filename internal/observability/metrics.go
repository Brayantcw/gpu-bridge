// Package observability exports namespace-level metrics from the scheduler and log relay.
package observability

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

// Avoid colliding with the namespace label added by ServiceMonitor discovery.
var labels = []string{"bridge_namespace"}

func gauge(name, help string) *prometheus.Desc {
	return prometheus.NewDesc("gpu_bridge_"+name, help, labels, nil)
}

var (
	queue        = gauge("queue_depth", "Jobs waiting for admission.")
	reservations = gauge("gpu_reservations", "GPU slots reserved in quota status.")
	capacity     = gauge("gpu_capacity", "Maximum concurrent GPUs.")
	estimated    = gauge("estimated_usd_cents", "Total estimated debits in the quota ledger.")
	accounted    = gauge("accounted_usd_cents", "Admission usage, substituting known charges for corresponding estimates.")
	confirmed    = gauge("confirmed_usd_cents", "Subtotal of known charges in the quota ledger.")
	unconfirmed  = gauge("unconfirmed_jobs", "Estimated debits without confirmed charges.")
	budget       = gauge("budget_usd_cents", "Monthly admission allowance.")
	unknown      = gauge("unknown_jobs", "Jobs whose execution state is unknown.")
	utilization  = gauge("gpu_utilization_percent", "Mean of the latest fresh utilization readings per reporting job.")
	memory       = gauge("gpu_memory_bytes", "Sum of the latest fresh GPU memory readings across reporting jobs.")
	reporting    = gauge("gpu_reporting_jobs", "Jobs contributing fresh GPU readings.")

	state = &collector{
		snapshots: make(map[string]values),
		logs:      make(map[string]map[string]reading),
	}
	failures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "gpu_bridge_failures_total", Help: "Observed transitions to Failed, including admission failures.",
	}, labels)
	wait       = duration("queue", "Seconds from creation to submission intent.")
	completion = duration("completion", "Seconds from creation to terminal status, including queue time.")
)

func duration(name, help string) *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "gpu_bridge_" + name + "_seconds", Help: help,
		Buckets: []float64{1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200},
	}, labels)
}

func init() {
	metrics.Registry.MustRegister(state, failures, wait, completion)
}

type values map[*prometheus.Desc]float64

type collector struct {
	mu        sync.Mutex
	snapshots map[string]values
	logs      map[string]map[string]reading
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{
		queue, reservations, capacity, estimated, accounted, confirmed, unconfirmed, budget, unknown,
		utilization, memory, reporting,
	} {
		ch <- desc
	}
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	emit := func(namespace string, gauges values) {
		for desc, v := range gauges {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, v, namespace)
		}
	}
	for namespace, gauges := range c.snapshots {
		emit(namespace, gauges)
	}
	now := time.Now()
	for namespace, samples := range c.logs {
		if gauges := aggregate(samples, now); gauges != nil {
			emit(namespace, gauges)
		} else {
			delete(c.logs, namespace)
		}
	}
}

// Snapshot replaces a complete namespace view, including removing stale quota gauges.
func Snapshot(namespace string, jobs []api.GPUJob, quota *api.GPUQuota) {
	v := values{queue: 0, unknown: 0}
	for i := range jobs {
		j := &jobs[i]
		if j.Status.FinishedAt != nil {
			continue
		}
		switch j.Status.Phase {
		case "", "Pending":
			if j.DeletionTimestamp.IsZero() {
				v[queue]++
			}
		case "Unknown":
			v[unknown]++
		}
	}
	if quota != nil {
		v[reservations] = float64(len(quota.Status.Reservations))
		v[capacity] = float64(quota.Spec.MaxConcurrentGPUs)
		v[budget] = float64(quota.Spec.MonthlyBudgetUSDCents)
		v[unconfirmed] = 0
		for uid, cents := range quota.Status.DebitsUSDCents {
			v[estimated] += float64(cents)
			if charge, ok := quota.Status.ConfirmedUSDCents[uid]; ok {
				v[accounted] += float64(charge)
			} else {
				v[accounted] += float64(cents)
				v[unconfirmed]++
			}
		}
		for _, cents := range quota.Status.ConfirmedUSDCents {
			v[confirmed] += float64(cents)
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(jobs) == 0 && quota == nil {
		delete(state.snapshots, namespace)
		return
	}
	state.snapshots[namespace] = v
	// Give rate/increase queries a baseline before the first observed event.
	failures.WithLabelValues(namespace)
	wait.WithLabelValues(namespace)
	completion.WithLabelValues(namespace)
}

// Transition records a persisted phase change, never a relist or reconciliation retry.
func Transition(j *api.GPUJob) {
	s := &j.Status
	if s.Phase == "Failed" {
		failures.WithLabelValues(j.Namespace).Inc()
	}
	if j.CreationTimestamp.IsZero() {
		return
	}
	switch s.Phase {
	case "Submitting":
		if !s.SubmittedAt.IsZero() && !s.SubmittedAt.Before(&j.CreationTimestamp) {
			wait.WithLabelValues(j.Namespace).Observe(s.SubmittedAt.Sub(j.CreationTimestamp.Time).Seconds())
		}
	case "Succeeded", "Failed", "Cancelled":
		if !s.FinishedAt.IsZero() && !s.FinishedAt.Before(&j.CreationTimestamp) {
			completion.WithLabelValues(j.Namespace).Observe(s.FinishedAt.Sub(j.CreationTimestamp.Time).Seconds())
		}
	}
}

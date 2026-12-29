package controller

import (
	"context"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
	"brayanto.dev/gpu-bridge/internal/provider"
)

const quotaName = "default"
const testCall = "fc-test"

// Drive both queues once without running informers in tests.
func cycle(ctx context.Context, r *GPUJobReconciler, q *api.GPUQuota) error {
	for _, fresh := range []bool{false, true} {
		if fresh {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(q)}); err != nil {
				return err
			}
		}
		var jobs api.GPUJobList
		if err := r.List(ctx, &jobs, client.InNamespace(q.Namespace)); err != nil {
			return err
		}
		for i := range jobs.Items {
			if fresh && jobs.Items[i].Status.Phase != reservedPhase {
				continue
			}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&jobs.Items[i])}
			if _, err := r.execution(ctx, req); err != nil {
				return err
			}
		}
	}
	return nil
}

type trialStub struct {
	request   *mnist.Request
	target    api.ModalTarget
	calls     int
	ambiguous bool
}

func TestLongTrialBudget(t *testing.T) {
	q := &api.GPUQuota{Spec: api.GPUQuotaSpec{MonthlyBudgetUSDCents: 5}}
	cost := trialAllowance(360)
	now := time.Now()
	if reserveTrial(q, "long", now, cost) {
		t.Fatal("long workload used short-run allowance")
	}
	q.Spec.MonthlyBudgetUSDCents = 10
	if !reserveTrial(q, "long", now, cost) {
		t.Fatal("could not reserve long run")
	}
	if !reserveTrial(q, "long", now, cost) || reserveTrial(q, "another", now, cost) {
		t.Fatal("expected one idempotent long-run reservation")
	}
}

func (s *trialStub) Launch(_ context.Context, j *api.GPUJob) (provider.Execution, error) {
	s.request = provider.TrainingRequest(j)
	s.target = *j.Status.ResolvedWorkload.Modal
	s.calls++
	if s.ambiguous {
		return provider.Execution{}, context.DeadlineExceeded
	}
	return provider.Execution{ID: testCall, Phase: provider.Submitted}, nil
}

func (*trialStub) Poll(context.Context, *api.GPUJob) (provider.Execution, error) {
	return provider.Execution{Phase: provider.Succeeded}, nil
}

func (*trialStub) Cancel(context.Context, string) error { return nil }

func TestTrainingAdmission(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const ns = "gpu-bridge-trial"
	const digits = "digits"
	q := &api.GPUQuota{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: quotaName},
		Spec: api.GPUQuotaSpec{MaxConcurrentGPUs: 1, AllowedWorkloads: []string{digits}, MonthlyBudgetUSDCents: 10}}
	w := &api.GPUWorkload{ObjectMeta: metav1.ObjectMeta{Name: digits},
		Spec: api.GPUWorkloadSpec{Provider: modalName, GPUType: "T4", MaxTimeoutSeconds: 360,
			Modal: &api.ModalTarget{App: "trainer", Function: "train", ResultFormat: mnist.Format}}}
	dataset := &api.GPUDataset{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "other"},
		Spec: api.GPUDatasetSpec{Volume: "wrong", SHA256: mnist.Digest}}
	data := dataset.DeepCopy()
	data.Name = digits
	data.Spec.Volume = mnist.DataVolume
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(q, &api.GPUJob{}).
		WithObjects(q, w, dataset, data).Build()
	stub := &trialStub{}
	r := GPUJobReconciler{Client: c, Modal: stub, Now: time.Now}
	for _, tc := range []struct{ name, reason string }{
		{"missing", "DatasetNotFound"}, {"other", "DatasetMismatch"}, {digits, "CallAccepted"},
	} {
		job := &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: ns, UID: types.UID(tc.name)},
			Spec: api.GPUJobSpec{WorkloadRef: w.Name, TimeoutSeconds: 360, Training: &api.TrainingSpec{DatasetRef: tc.name, Epochs: 3}}}
		if err := c.Create(ctx, job); err != nil {
			t.Fatal(err)
		}
		if err := cycle(ctx, &r, q); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(job), job); err != nil {
			t.Fatal(err)
		}
		if job.Status.Reason != tc.reason {
			t.Fatalf("%s: got %+v", tc.name, job.Status)
		}
	}
	want := mnist.Request{Run: digits, SHA256: mnist.Digest, Epochs: 3}
	if stub.calls != 1 || !reflect.DeepEqual(stub.request, &want) {
		t.Fatalf("unexpected training calls: %+v", stub)
	}
}

func TestTrialAdmission(t *testing.T) {
	const t4Benchmark = "custom-python-v2"
	for _, ambiguous := range []bool{false, true} {
		ctx := t.Context()
		scheme := runtime.NewScheme()
		if err := api.AddToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		q := &api.GPUQuota{ObjectMeta: metav1.ObjectMeta{Namespace: "gpu-bridge-trial", Name: quotaName},
			Spec: api.GPUQuotaSpec{MaxConcurrentGPUs: 1, AllowedWorkloads: []string{t4Benchmark}, MonthlyBudgetUSDCents: trialCents}}
		j := &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Namespace: q.Namespace, Name: "first", UID: "one"},
			Spec: api.GPUJobSpec{WorkloadRef: t4Benchmark, TimeoutSeconds: 120}}
		target := api.ModalTarget{App: "custom-app", Function: "run", ResultFormat: "discard"}
		w := &api.GPUWorkload{ObjectMeta: metav1.ObjectMeta{Name: t4Benchmark},
			Spec: api.GPUWorkloadSpec{Provider: modalName, GPUType: "T4", MaxTimeoutSeconds: 120, Modal: &target}}
		c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(q, j).WithObjects(q, j, w).Build()
		stub := &trialStub{ambiguous: ambiguous}
		now := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
		run := func() {
			r := GPUJobReconciler{Client: c, Modal: stub, Now: func() time.Time { return now }}
			if err := cycle(ctx, &r, q); err != nil {
				t.Fatal(err)
			}

			if err := c.Get(ctx, client.ObjectKeyFromObject(j), j); err != nil {
				t.Fatal(err)
			}
		}
		run()
		if stub.target != target || j.Status.ResolvedWorkload == nil || *j.Status.ResolvedWorkload.Modal != target {
			t.Fatal("catalog target not used and persisted")
		}
		if err := c.Delete(ctx, w); err != nil {
			t.Fatal(err)
		}
		run()
		if stub.calls != 1 {
			t.Fatal("duplicate paid submission")
		}
		if ambiguous {
			if j.Status.Phase != "Unknown" || len(j.Finalizers) == 0 {
				t.Fatal("lost ambiguous submission")
			}
			continue
		}
		if j.Status.Phase != provider.Succeeded {
			t.Fatal(j.Status)
		}
		if err := c.Delete(ctx, j); err != nil {
			t.Fatal(err)
		}
		w.ResourceVersion = ""
		if err := c.Create(ctx, w); err != nil {
			t.Fatal(err)
		}
		j.ObjectMeta = metav1.ObjectMeta{Namespace: q.Namespace, Name: "second", UID: "two"}
		j.Status = api.GPUJobStatus{}
		if err := c.Create(ctx, j); err != nil {
			t.Fatal(err)
		}
		run()
		if stub.calls != 1 || j.Status.Reason != "BudgetExceeded" {
			t.Fatal("deletion reset the allowance")
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(q), q); err != nil {
			t.Fatal(err)
		}
		if !reserveTrial(q, "next", now.Add(time.Minute), trialCents) {
			t.Fatal("UTC month did not roll over")
		}
	}
}

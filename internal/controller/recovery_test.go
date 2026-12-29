package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	core "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/provider"
)

type outage struct {
	trialStub
	cancelledID string
}

func (*outage) VerifyInputs(context.Context, *api.GPUJob) error {
	return errors.New("remote archive missing")
}

func TestPreflightFailureDoesNotChargeOrLaunch(t *testing.T) {
	r, j, q, o := paidFixture(t, interceptor.Funcs{})
	j.Spec.Training = &api.TrainingSpec{DatasetRef: "missing", Epochs: 2}
	if err := r.Update(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	step(t, r, j)
	if err := r.Get(t.Context(), client.ObjectKeyFromObject(q), q); err != nil {
		t.Fatal(err)
	}
	if j.Status.Reason != "InputVerificationFailed" || o.calls > 0 || len(q.Status.DebitsUSDCents) != 0 {
		t.Fatalf("unexpected launch or debit: %+v %+v", j.Status, q.Status)
	}
}

func TestManualRecoveryDoesNotResubmit(t *testing.T) {
	r, j, _, o := paidFixture(t, interceptor.Funcs{})
	o.ambiguous = true
	step(t, r, j)
	j.Status.Recovery = &api.JobRecovery{CallID: testCall, Reason: "matched provider record", RecordedAt: metav1.Now()}
	if err := r.Status().Update(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	step(t, r, j)
	if j.Status.ProviderCallID != testCall || o.calls != 1 {
		t.Fatalf("recovery lost identity: %+v", j.Status)
	}
}

func TestRotationPreservesFIFOWithinWorkloads(t *testing.T) {
	job := func(name string) *api.GPUJob { return &api.GPUJob{Spec: api.GPUJobSpec{WorkloadRef: name}} }
	a, b, c, d := job("one"), job("one"), job("two"), job("two")
	got := roundRobin([]*api.GPUJob{a, b, c, d}, "one")
	if got[0] != c || got[1] != a || got[2] != d || got[3] != b {
		t.Fatal("unexpected rotation")
	}
}

func (*outage) Poll(context.Context, *api.GPUJob) (provider.Execution, error) {
	return provider.Execution{}, context.DeadlineExceeded
}

func (o *outage) Cancel(_ context.Context, id string) error {
	o.cancelledID = id
	return nil
}

func paidFixture(t *testing.T, hooks interceptor.Funcs) (*GPUJobReconciler, *api.GPUJob, *api.GPUQuota, *outage) {
	t.Helper()
	s := runtime.NewScheme()
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	const ns = "gpu-bridge-trial"
	j := &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "attempt", UID: "run-1", Finalizers: []string{finalizer}},
		Spec: api.GPUJobSpec{WorkloadRef: "model", TimeoutSeconds: 30},
		Status: api.GPUJobStatus{Phase: reservedPhase, Provider: modalName, ReservedUSDCents: 5,
			ResolvedWorkload: &api.GPUWorkloadSpec{Provider: modalName, Modal: &api.ModalTarget{ResultFormat: "discard"}}}}
	q := &api.GPUQuota{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: quotaName},
		Spec:   api.GPUQuotaSpec{MaxConcurrentGPUs: 1, MonthlyBudgetUSDCents: 5, AllowedWorkloads: []string{"model"}},
		Status: api.GPUQuotaStatus{Reservations: map[string]string{string(j.UID): j.Name}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(j, q).WithStatusSubresource(j, q).WithInterceptorFuncs(hooks).Build()
	o := &outage{}
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	return &GPUJobReconciler{Client: c, LedgerNamespace: "platform", Modal: o, Now: func() time.Time { return now }}, j, q, o
}

func step(t *testing.T, r *GPUJobReconciler, j *api.GPUJob) {
	t.Helper()
	key := client.ObjectKeyFromObject(j)
	if _, err := r.execution(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), key, j); err != nil {
		t.Fatal(err)
	}
}

func TestConflictAndLostStatusResponse(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		fail := true
		hooks := interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object,
			opts ...client.SubResourceUpdateOption) error {
			if j, ok := obj.(*api.GPUJob); ok && fail && j.Status.ProviderCallID != "" {
				if persistent {
					return context.DeadlineExceeded
				}
				fail = false
				return kerrors.NewConflict(api.GroupVersion.WithResource("gpujobs").GroupResource(), j.Name, errors.New("conflict"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		}}
		r, j, _, o := paidFixture(t, hooks)
		_, err := r.execution(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(j)})
		if persistent {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected status outage: %v", err)
			}
			fail = false
			step(t, r, j)
		} else if err != nil {
			t.Fatal(err)
		}
		step(t, r, j)
		if o.calls != 1 || j.Status.ProviderCallID != testCall || j.Status.Phase != unknown {
			t.Fatalf("lost call: %+v", j.Status)
		}
	}
}

func TestCancelWhileInspectionUnavailable(t *testing.T) {
	for _, deleting := range []bool{false, true} {
		r, j, q, o := paidFixture(t, interceptor.Funcs{})
		step(t, r, j)
		if deleting {
			if err := r.Delete(t.Context(), j); err != nil {
				t.Fatal(err)
			}
		} else {
			r.Now = func() time.Time { return j.Status.SubmittedAt.Add(time.Minute) }
		}
		step(t, r, j)
		if err := r.Get(t.Context(), client.ObjectKeyFromObject(q), q); err != nil {
			t.Fatal(err)
		}
		if o.cancelledID != testCall || j.Status.Phase != cancelling || len(q.Status.Reservations) != 1 || len(j.Finalizers) == 0 {
			t.Fatalf("lost cancellation or released early: %+v", j.Status)
		}
	}
}

func TestLedgerRehydratesAndReconciles(t *testing.T) {
	r, j, q, _ := paidFixture(t, interceptor.Funcs{})
	step(t, r, j)
	cm := &core.ConfigMap{}
	key := client.ObjectKey{Namespace: r.LedgerNamespace, Name: ledgerName(q.Namespace, "2026-12")}
	if err := r.Get(t.Context(), key, cm); err != nil {
		t.Fatal(err)
	}
	cm.Data["confirmed.run-1"] = "2"
	if err := r.Update(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
	q.Status = api.GPUQuotaStatus{}
	if err := r.syncLedger(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if q.Status.DebitsUSDCents["run-1"] != 5 || reserveTrial(q, "next", r.Now(), 4) || !reserveTrial(q, "next", r.Now(), 3) {
		t.Fatalf("incorrect accounting: %+v", q.Status)
	}
}

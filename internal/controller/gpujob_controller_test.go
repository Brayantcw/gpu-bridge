package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/provider"
)

const benchmark = "matmul-a10-v1"

var _ = Describe("Single-GPU admission", func() {
	var ns string
	var now time.Time
	var fake provider.Fake
	var quota *api.GPUQuota

	BeforeEach(func() {
		namespace := &core.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "team-"}}
		Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
		ns = namespace.Name
		now = time.Now().UTC().Truncate(time.Second)
		fake = provider.Fake{Client: k8sClient, Namespace: ns, Now: func() time.Time { return now }}
		workload := &api.GPUWorkload{
			ObjectMeta: metav1.ObjectMeta{Name: benchmark},
			Spec:       api.GPUWorkloadSpec{Provider: "fake", GPUType: "A10", MaxTimeoutSeconds: 120},
		}
		Expect(k8sClient.Create(ctx, workload)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
		quota = &api.GPUQuota{
			ObjectMeta: metav1.ObjectMeta{Name: quotaName, Namespace: ns},
			Spec:       api.GPUQuotaSpec{MaxConcurrentGPUs: 1, AllowedWorkloads: []string{benchmark}},
		}
		Expect(k8sClient.Create(ctx, quota)).To(Succeed())
	})

	job := func(name string) *api.GPUJob {
		return &api.GPUJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       api.GPUJobSpec{WorkloadRef: benchmark, TimeoutSeconds: 120},
		}
	}
	refresh := func(obj client.Object) {
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
	}
	reconcile := func() {
		r := &GPUJobReconciler{Client: k8sClient, Provider: fake, Now: fake.Now}
		Expect(cycle(ctx, r, quota)).To(Succeed())
		refresh(quota)
	}

	It("rejects an allowlisted name missing from the catalog", func() {
		quota.Spec.AllowedWorkloads = []string{"absent"}
		Expect(k8sClient.Update(ctx, quota)).To(Succeed())
		j := job("unregistered")
		j.Spec.WorkloadRef = "absent"
		Expect(k8sClient.Create(ctx, j)).To(Succeed())
		reconcile()
		refresh(j)
		Expect(j.Status.Reason).To(Equal("WorkloadNotFound"))
		Expect(quota.Status.Reservations).To(BeEmpty())
	})

	It("holds the reservation until a restarted controller confirms cancellation", func() {
		first, second := job("a"), job("b")
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		reconcile()
		refresh(first)
		refresh(second)
		Expect(first.Status.Phase).To(Equal("Running"))
		Expect(second.Status.Phase).To(Equal("Pending"))
		Expect(k8sClient.Delete(ctx, first)).To(Succeed())
		reconcile()
		now = now.Add(4 * time.Second)
		reconcile()
		refresh(first)
		refresh(second)
		Expect(first.Status.Phase).To(Equal("Cancelling"))
		Expect(second.Status.ProviderCallID).To(BeEmpty())
		Expect(quota.Status.Reservations).To(Equal(map[string]string{string(first.UID): first.Name}))
		now = now.Add(time.Second)
		reconcile()
		refresh(second)
		Expect(second.Status.Phase).To(Equal("Running"))
		Expect(quota.Status.Reservations).To(Equal(map[string]string{string(second.UID): second.Name}))
		now = now.Add(time.Minute)
		reconcile()
		refresh(second)
		Expect(second.Status.Phase).To(Equal("Succeeded"))
		Expect(quota.Status.Reservations).To(BeEmpty())
	})

	It("recovers a submission without a saved call ID and enforces its original deadline", func() {
		j := job("recover")
		j.Spec.TimeoutSeconds = 10
		j.Finalizers = []string{finalizer}
		Expect(k8sClient.Create(ctx, j)).To(Succeed())
		j.Status.Phase = "Submitting"
		Expect(k8sClient.Status().Update(ctx, j)).To(Succeed())
		call, err := fake.Submit(ctx, string(j.UID))
		Expect(err).NotTo(HaveOccurred())
		now = now.Add(10 * time.Second)
		reconcile()
		refresh(j)
		Expect(j.Status.ProviderCallID).To(Equal(call.ID))
		Expect(j.Status.StartedAt.Time).To(BeTemporally("==", call.Started))
		Expect(j.Status.Phase).To(Equal("Cancelling"))
		now = now.Add(5 * time.Second)
		reconcile()
		refresh(j)
		Expect(j.Status.Reason).To(Equal("DeadlineExceeded"))
		Expect(quota.Status.Reservations).To(BeEmpty())
	})

	It("rejects invalid requests before starting executions", func() {
		j := job("invalid")
		j.Spec.TimeoutSeconds = 361
		Expect(k8sClient.Create(ctx, j)).NotTo(Succeed())
		j.Spec.TimeoutSeconds = 121
		Expect(k8sClient.Create(ctx, j)).To(Succeed())
		reconcile()
		refresh(j)
		Expect(j.Status.Reason).To(Equal("TimeoutExceeded"))
		j = job("denied")
		j.Spec.WorkloadRef = "unapproved"
		Expect(k8sClient.Create(ctx, j)).To(Succeed())
		j.Spec.WorkloadRef = benchmark
		Expect(k8sClient.Update(ctx, j)).NotTo(Succeed())
		reconcile()
		refresh(j)
		Expect(j.Status.Reason).To(Equal("WorkloadDenied"))
		var calls core.ConfigMapList
		Expect(k8sClient.List(ctx, &calls, client.InNamespace(ns))).To(Succeed())
		Expect(calls.Items).To(BeEmpty())
	})

	It("releases a missing fake execution while preserving its queued neighbor", func() {
		first, second := job("a"), job("b")
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		reconcile()
		refresh(first)
		Expect(fake.Forget(ctx, first.Status.ProviderCallID)).To(Succeed())
		reconcile()
		refresh(first)
		refresh(second)
		Expect(first.Status.Reason).To(Equal("ExecutionMissing"))
		Expect(first.Finalizers).To(BeEmpty())
		Expect(second.Status.Phase).To(Equal("Running"))
	})
})

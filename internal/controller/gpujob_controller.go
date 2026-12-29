package controller

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/observability"
	"brayanto.dev/gpu-bridge/internal/provider"
)

const (
	fakeName      = "fake"
	modalName     = "modal"
	finalizer     = "bridge.brayanto.dev/execution"
	reservedPhase = "Reserved"
	submitting    = "Submitting"
	pending       = "Pending"
	unknown       = "Unknown"
	cancelling    = "Cancelling"
	cancelled     = "Cancelled"
)

type GPUJobReconciler struct {
	client.Client
	LedgerNamespace string
	PaidNamespaces  map[string]bool
	Provider        provider.Backend
	Modal           provider.Backend
	Now             func() time.Time
}

func (r *GPUJobReconciler) paidNamespace(ns string) bool {
	if len(r.PaidNamespaces) == 0 {
		return ns == "gpu-bridge-trial"
	}
	return r.PaidNamespaces[ns]
}

func (r *GPUJobReconciler) backend(name string) provider.Backend {
	switch name {
	case fakeName:
		return r.Provider
	case modalName:
		return r.Modal
	default:
		return nil
	}
}

// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs/finalizers,verbs=update
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpuquotas,verbs=get;list;watch
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpuworkloads,verbs=get
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpudatasets,verbs=get
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs/status;gpuquotas/status,verbs=get;update

func (r *GPUJobReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Admission serializes quota changes per namespace. Remote polling never
	// occupies the admission worker or requires a scan of completed jobs.
	queue := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: obj.GetNamespace(), Name: "default"}}}
	})
	if err := ctrl.NewControllerManagedBy(mgr).Named("gpujob-admission").
		WithOptions(controller.Options{MaxConcurrentReconciles: 4}).
		Watches(&api.GPUJob{}, queue).Watches(&api.GPUQuota{}, queue).Complete(r); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).Named("gpujob-execution").
		WithOptions(controller.Options{MaxConcurrentReconciles: 8}).
		For(&api.GPUJob{}).Complete(reconcile.Func(r.execution))
}

func active(j *api.GPUJob) bool {
	return j.Status.FinishedAt == nil && j.Status.Phase != "" && j.Status.Phase != pending
}

func (r *GPUJobReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	q := &api.GPUQuota{}
	if err := r.Get(ctx, req.NamespacedName, q); err != nil {
		if !kerrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		q = nil
	}
	var jobs api.GPUJobList
	if err := r.List(ctx, &jobs, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	defer observability.Snapshot(req.Namespace, jobs.Items, q)
	reserved := make(map[string]string)
	var waiting []*api.GPUJob
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if active(j) {
			reserved[string(j.UID)] = j.Name
		} else if j.Status.FinishedAt == nil && j.DeletionTimestamp.IsZero() {
			waiting = append(waiting, j)
		}
	}
	if q != nil {
		before := q.DeepCopy()
		q.Status.Reservations = reserved
		if err := r.syncLedger(ctx, q); err != nil {
			return ctrl.Result{}, err
		}
		if !maps.Equal(before.Status.Reservations, reserved) || !sameBudget(before, q) {
			if err := r.Status().Update(ctx, q); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	slices.SortFunc(waiting, func(a, b *api.GPUJob) int {
		if d := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})
	if q != nil && q.Spec.QueuePolicy == "RoundRobin" {
		waiting = roundRobin(waiting, q.Status.LastWorkload)
	}
	catalog := map[string]*api.GPUWorkload{}
	var failures []error
	for _, j := range waiting {
		if q != nil && len(q.Status.Reservations) >= int(q.Spec.MaxConcurrentGPUs) {
			if err := r.status(ctx, j, pending, "WaitingForCapacity"); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if err := r.admit(ctx, j, q, catalog); err != nil {
			// A failed quota write invalidates this snapshot, never allocate from it.
			if kerrors.IsConflict(err) {
				return ctrl.Result{}, err
			}
			failures = append(failures, err)
		}
	}
	return ctrl.Result{}, errors.Join(failures...)
}

func (r *GPUJobReconciler) admit(ctx context.Context, j *api.GPUJob, q *api.GPUQuota, catalog map[string]*api.GPUWorkload) error {
	if q == nil {
		return r.status(ctx, j, provider.Failed, "MissingQuota")
	}
	name := j.Spec.WorkloadRef
	if !slices.Contains(q.Spec.AllowedWorkloads, name) {
		return r.status(ctx, j, provider.Failed, "WorkloadDenied")
	}
	w := catalog[name]
	if w == nil {
		w = &api.GPUWorkload{}
		if err := r.Get(ctx, client.ObjectKey{Name: name}, w); err != nil {
			if kerrors.IsNotFound(err) {
				return r.status(ctx, j, provider.Failed, "WorkloadNotFound")
			}
			return err
		}
		catalog[name] = w
	}
	paid := w.Spec.Provider == modalName
	switch {
	case !w.DeletionTimestamp.IsZero() || (!paid && w.Spec.Provider != fakeName):
		return r.status(ctx, j, provider.Failed, "WorkloadUnavailable")
	case j.Spec.TimeoutSeconds > w.Spec.MaxTimeoutSeconds:
		return r.status(ctx, j, provider.Failed, "TimeoutExceeded")
	case paid && (r.Modal == nil || !r.paidNamespace(j.Namespace)):
		return r.status(ctx, j, provider.Failed, "ModalDisabled")
	case paid && len(r.PaidNamespaces) > 0 && (w.Spec.Modal == nil || w.Spec.Modal.Version == 0):
		return r.status(ctx, j, provider.Failed, "UnpinnedRelease")
	case paid && (w.Spec.Modal == nil || w.Spec.GPUType != "T4" || q.Spec.MaxConcurrentGPUs != 1):
		return r.status(ctx, j, provider.Failed, "InvalidTrialPolicy")
	}
	// A metadata update replaces the in-memory status. Capture the resolved
	// inputs only after the finalizer is persisted.
	if controllerutil.AddFinalizer(j, finalizer) {
		if err := r.Update(ctx, j); err != nil {
			return err
		}
	}
	j.Status.Provider = w.Spec.Provider
	j.Status.ResolvedWorkload = w.Spec.DeepCopy()
	reason, err := r.resolveTraining(ctx, j)
	if err != nil {
		return err
	}
	if reason != "" {
		return r.status(ctx, j, provider.Failed, reason)
	}
	if paid {
		cents := trialAllowance(w.Spec.MaxTimeoutSeconds)
		if !reserveTrial(q.DeepCopy(), string(j.UID), r.Now(), cents) {
			return r.status(ctx, j, provider.Failed, "BudgetExceeded")
		}
		j.Status.ReservedUSDCents = cents
	}
	if q.Status.Reservations == nil {
		q.Status.Reservations = make(map[string]string)
	}
	q.Status.Reservations[string(j.UID)] = j.Name
	if q.Spec.QueuePolicy == "RoundRobin" {
		q.Status.LastWorkload = j.Spec.WorkloadRef
	}
	if err := r.Status().Update(ctx, q); err != nil {
		return err
	}

	return r.status(ctx, j, reservedPhase, "CapacityReserved")
}

// Rotate between workload queues while preserving FIFO within each one.
func roundRobin(waiting []*api.GPUJob, last string) []*api.GPUJob {
	groups := make(map[string][]*api.GPUJob)
	var names []string
	for _, job := range waiting {
		name := job.Spec.WorkloadRef
		if _, exists := groups[name]; !exists {
			names = append(names, name)
		}
		groups[name] = append(groups[name], job)
	}
	slices.Sort(names)
	first, _ := slices.BinarySearch(names, last)
	if first < len(names) && names[first] == last {
		first++
	}
	names = append(names[first:], names[:first]...)
	order := make([]*api.GPUJob, 0, len(waiting))
	for len(names) > 0 {
		next := names[:0]
		for _, name := range names {
			order = append(order, groups[name][0])
			groups[name] = groups[name][1:]
			if len(groups[name]) > 0 {
				next = append(next, name)
			}
		}
		names = next
	}
	return order
}

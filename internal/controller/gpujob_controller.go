package controller

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
	"brayanto.dev/gpu-bridge/internal/provider"
)

const (
	fakeName   = "fake"
	finalizer  = "bridge.brayanto.dev/execution"
	cancelling = "Cancelling"
)

type ModalExecutor interface {
	Submit(context.Context, api.ModalTarget, *mnist.Request) (provider.Execution, error)
	Inspect(context.Context, string, string) (provider.Execution, error)
	Cancel(context.Context, string) error
}

type Provider interface {
	Submit(context.Context, string) (provider.Execution, error)
	Inspect(context.Context, string) (provider.Execution, error)
	Cancel(context.Context, string) error
	Lookup(context.Context, string) (provider.Execution, error)
	Forget(context.Context, string) error
}

type GPUJobReconciler struct {
	client.Client
	Provider Provider
	Modal    ModalExecutor
	Now      func() time.Time
}

// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs/finalizers,verbs=update
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpuquotas,verbs=get;list;watch
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpuworkloads,verbs=get
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpudatasets,verbs=get
// +kubebuilder:rbac:groups=bridge.brayanto.dev,resources=gpujobs/status;gpuquotas/status,verbs=get;update

func (r *GPUJobReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Both watches enqueue the same key so the workqueue serializes each namespace.
	queue := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: obj.GetNamespace(), Name: "default"}}}
	})
	return ctrl.NewControllerManagedBy(mgr).Named("gpujob").
		Watches(&api.GPUJob{}, queue).Watches(&api.GPUQuota{}, queue).Complete(r)
}

func (r *GPUJobReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	q := &api.GPUQuota{}
	if err := r.Get(ctx, req.NamespacedName, q); err != nil {
		if !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		q = nil
	}
	var jobs api.GPUJobList
	if err := r.List(ctx, &jobs, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	slices.SortFunc(jobs.Items, func(a, b api.GPUJob) int {
		if d := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})
	reserved := make(map[string]string)
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if active(j) {
			reserved[string(j.UID)] = j.Name
			if err := r.monitor(ctx, j); err != nil {
				return ctrl.Result{}, err
			}
		}
		if !active(j) && (j.Status.FinishedAt != nil || !j.DeletionTimestamp.IsZero()) {
			if err := r.cleanup(ctx, j); err != nil {
				return ctrl.Result{}, err
			}
			delete(reserved, string(j.UID))
		}
	}
	if q != nil && !maps.Equal(reserved, q.Status.Reservations) {
		q.Status.Reservations = reserved
		if err := r.Status().Update(ctx, q); err != nil {
			return ctrl.Result{}, err
		}
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if active(j) || j.Status.FinishedAt != nil || !j.DeletionTimestamp.IsZero() {
			continue
		}
		if err := r.admit(ctx, j, q); err != nil {
			return ctrl.Result{}, err
		}
	}
	if len(reserved) > 0 || (q != nil && len(q.Status.Reservations) > 0) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, nil
}

func active(j *api.GPUJob) bool {
	return j.Status.FinishedAt == nil && j.Status.Phase != "" && j.Status.Phase != "Pending"
}

func (r *GPUJobReconciler) admit(ctx context.Context, j *api.GPUJob, q *api.GPUQuota) error {
	if q == nil {
		return r.status(ctx, j, "Failed", "MissingQuota")
	}
	if !slices.Contains(q.Spec.AllowedWorkloads, j.Spec.WorkloadRef) {
		return r.status(ctx, j, "Failed", "WorkloadDenied")
	}
	var workload api.GPUWorkload
	if err := r.Get(ctx, client.ObjectKey{Name: j.Spec.WorkloadRef}, &workload); err != nil {
		if errors.IsNotFound(err) {
			return r.status(ctx, j, "Failed", "WorkloadNotFound")
		}
		return err
	}
	paid := workload.Spec.Provider == modalName
	cents := trialAllowance(workload.Spec.MaxTimeoutSeconds)
	j.Status.Provider = workload.Spec.Provider
	switch {
	case !workload.DeletionTimestamp.IsZero() || (!paid && workload.Spec.Provider != fakeName):
		return r.status(ctx, j, "Failed", "WorkloadUnavailable")
	case j.Spec.TimeoutSeconds > workload.Spec.MaxTimeoutSeconds:
		return r.status(ctx, j, "Failed", "TimeoutExceeded")
	case paid && (r.Modal == nil || j.Namespace != "gpu-bridge-trial"):
		return r.status(ctx, j, "Failed", "ModalDisabled")
	case paid && (workload.Spec.Modal == nil || workload.Spec.GPUType != "T4" || q.Spec.MaxConcurrentGPUs != 1):
		return r.status(ctx, j, "Failed", "InvalidTrialPolicy")
	}
	training := paid && workload.Spec.Modal.ResultFormat == mnist.Format
	reason, err := r.validateDataset(ctx, j, training)
	if err != nil {
		return err
	}
	if reason != "" {
		return r.status(ctx, j, "Failed", reason)
	}

	switch {
	case len(q.Status.Reservations) >= int(q.Spec.MaxConcurrentGPUs):
		return r.status(ctx, j, "Pending", "WaitingForCapacity")
	case paid && !reserveTrial(q, string(j.UID), r.Now(), cents):
		return r.status(ctx, j, "Failed", "BudgetExceeded")
	}
	if controllerutil.AddFinalizer(j, finalizer) {
		if err := r.Update(ctx, j); err != nil {
			return err
		}
	}
	if q.Status.Reservations == nil {
		q.Status.Reservations = make(map[string]string)
	}
	q.Status.Reservations[string(j.UID)] = j.Name
	if err := r.Status().Update(ctx, q); err != nil {
		return err
	}
	j.Status.Provider = workload.Spec.Provider
	j.Status.ResolvedWorkload = &workload.Spec
	if training {
		j.Status.DatasetSHA256 = mnist.Digest
		j.Status.ArtifactVolume = mnist.ModelVolume
		j.Status.ArtifactPath = "/" + string(j.UID)
	}
	if paid {
		j.Status.ReservedUSDCents = cents
		t := metav1.NewTime(r.Now())
		j.Status.SubmittedAt = &t
	}
	if err := r.status(ctx, j, "Submitting", "Reserved"); err != nil {
		return err
	}
	if paid {
		return r.submitModal(ctx, j)
	}
	return r.monitor(ctx, j)
}

func (r *GPUJobReconciler) validateDataset(ctx context.Context, j *api.GPUJob, training bool) (string, error) {
	if training != (j.Spec.Training != nil) {
		return "InvalidTrainingSpec", nil
	}
	if !training {
		return "", nil
	}
	var dataset api.GPUDataset
	key := client.ObjectKey{Namespace: j.Namespace, Name: j.Spec.Training.DatasetRef}
	if err := r.Get(ctx, key, &dataset); err != nil {
		if errors.IsNotFound(err) {
			return "DatasetNotFound", nil
		}
		return "", err
	}
	if !dataset.DeletionTimestamp.IsZero() || dataset.Spec.Volume != mnist.DataVolume || dataset.Spec.SHA256 != mnist.Digest {
		return "DatasetMismatch", nil
	}
	return "", nil
}

func (r *GPUJobReconciler) monitor(ctx context.Context, j *api.GPUJob) error {
	if j.Status.Provider == modalName {
		return r.monitorModal(ctx, j)
	}
	j.Status.Provider = fakeName
	var ex provider.Execution
	var err error
	deleting := !j.DeletionTimestamp.IsZero()
	if j.Status.ProviderCallID == "" {
		ex, err = r.Provider.Lookup(ctx, string(j.UID))
		if errors.IsNotFound(err) {
			if deleting {
				return r.status(ctx, j, "Cancelled", "DeletedBeforeSubmission")
			}
			ex, err = r.Provider.Submit(ctx, string(j.UID))
		}
	} else {
		ex, err = r.Provider.Inspect(ctx, j.Status.ProviderCallID)
	}
	if errors.IsNotFound(err) {
		return r.status(ctx, j, "Unknown", "ExecutionMissing")
	}
	if err != nil {
		return err
	}
	j.Status.ProviderCallID = ex.ID
	start := metav1.NewTime(ex.Started)
	j.Status.StartedAt = &start
	switch ex.Phase {
	case "Succeeded":
		return r.status(ctx, j, "Succeeded", "Completed")
	case "Cancelled":
		if deleting {
			return r.status(ctx, j, "Cancelled", "Deleted")
		}
		return r.status(ctx, j, "Failed", "DeadlineExceeded")
	}
	if deleting || j.Status.Phase == cancelling || !r.Now().Before(ex.Started.Add(time.Duration(j.Spec.TimeoutSeconds)*time.Second)) {
		if err := r.Provider.Cancel(ctx, ex.ID); err != nil {
			return err
		}
		return r.status(ctx, j, cancelling, "WaitingForStop")
	}
	return r.status(ctx, j, "Running", "ExecutionStarted")
}

func (r *GPUJobReconciler) cleanup(ctx context.Context, j *api.GPUJob) error {
	if !controllerutil.ContainsFinalizer(j, finalizer) {
		return nil
	}
	if j.Status.ProviderCallID != "" && j.Status.Provider == fakeName {
		if err := r.Provider.Forget(ctx, j.Status.ProviderCallID); err != nil {
			return err
		}
	}
	controllerutil.RemoveFinalizer(j, finalizer)
	return r.Update(ctx, j)
}

func (r *GPUJobReconciler) status(ctx context.Context, j *api.GPUJob, phase, reason string) error {
	if j.Status.Phase == phase && j.Status.Reason == reason {
		return nil
	}
	j.Status.Phase, j.Status.Reason = phase, reason
	done := metav1.ConditionFalse
	switch phase {
	case "Succeeded", "Failed", "Cancelled":
		t := metav1.NewTime(r.Now())
		j.Status.FinishedAt = &t
		done = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&j.Status.Conditions, metav1.Condition{
		Type: "Finished", Status: done, Reason: reason, Message: phase, ObservedGeneration: j.Generation,
	})
	if err := r.Status().Update(ctx, j); err != nil {
		return err
	}
	ctrl.LoggerFrom(ctx).Info("GPUJob phase changed", "job", client.ObjectKeyFromObject(j).String(),
		"provider", j.Status.Provider, "callID", j.Status.ProviderCallID, "phase", phase, "reason", reason)
	return nil
}

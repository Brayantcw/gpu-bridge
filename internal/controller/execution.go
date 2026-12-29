package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/observability"
	"brayanto.dev/gpu-bridge/internal/provider"
)

func (r *GPUJobReconciler) execution(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var j api.GPUJob
	if err := r.Get(ctx, req.NamespacedName, &j); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if active(&j) {
		if err := r.advance(ctx, &j); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !active(&j) {
		if j.Status.FinishedAt != nil || !j.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, r.cleanup(ctx, &j)
		}
		return ctrl.Result{}, nil
	}
	// A lost submission cannot be recovered by repeatedly polling a missing ID.
	if j.Status.Phase == unknown && j.Status.ProviderCallID == "" {
		return ctrl.Result{}, nil
	}
	delay := time.Second
	if j.Status.Provider == modalName {
		delay = 3 * time.Second
	}
	if j.Status.Phase == unknown {
		delay = 15 * time.Second
	}
	if start := j.Status.SubmittedAt; start != nil {
		remaining := start.Add(time.Duration(j.Spec.TimeoutSeconds) * time.Second).Sub(r.Now())
		if remaining > 0 {
			delay = min(delay, remaining)
		}
	}
	return ctrl.Result{RequeueAfter: delay}, nil
}

func (r *GPUJobReconciler) advance(ctx context.Context, j *api.GPUJob) error {
	if j.Status.Phase == unknown && j.Status.Recovery != nil && j.Status.Recovery.ConfirmedStopped {
		return r.status(ctx, j, provider.Failed, "OperatorConfirmedStopped")
	}
	if j.Status.Provider == "" {
		j.Status.Provider = fakeName
	} // pre-catalog fake records
	b := r.backend(j.Status.Provider)
	if j.Status.Phase == reservedPhase {
		if !j.DeletionTimestamp.IsZero() {
			return r.status(ctx, j, cancelled, "DeletedBeforeSubmission")
		}
		if b == nil {
			return r.status(ctx, j, provider.Failed, "ProviderDisabled")
		}
		if verifier, ok := b.(provider.InputVerifier); ok && j.Spec.Training != nil {
			if err := verifier.VerifyInputs(ctx, j); err != nil {
				return r.status(ctx, j, provider.Failed, "InputVerificationFailed")
			}
		}
		t := metav1.NewTime(r.Now())
		j.Status.SubmittedAt = &t
		if err := r.status(ctx, j, submitting, "IntentRecorded"); err != nil {
			return err
		}
		if j.Status.Provider == modalName {
			if err := r.charge(ctx, j); err != nil {
				return errors.Join(err, r.status(ctx, j, provider.Failed, "BudgetCommitFailed"))
			}
		}
		return r.launch(ctx, j, b)
	}
	if b == nil {
		return r.status(ctx, j, unknown, "ProviderDisabled")
	}
	if j.Status.ProviderCallID == "" {
		return r.recover(ctx, j, b)
	}
	return r.poll(ctx, j, b)
}

func (r *GPUJobReconciler) launch(ctx context.Context, j *api.GPUJob, b provider.Backend) error {
	ex, err := b.Launch(ctx, j)
	if err != nil {
		if _, ok := b.(provider.Recoverable); ok {
			return err
		}
		return r.status(ctx, j, unknown, "SubmissionUnconfirmed")
	}
	if ex.Phase == provider.Failed {
		return r.status(ctx, j, provider.Failed, ex.Reason)
	}
	if ex.ID == "" {
		return r.status(ctx, j, unknown, "SubmissionUnconfirmed")
	}
	if j.Status.Provider == modalName {
		return r.persistCall(ctx, j, ex.ID)
	}
	j.Status.ProviderCallID = ex.ID
	return r.observed(ctx, j, b, ex)
}

// Journal the accepted ID independently. A conflict on the job can only
// retry recording this identity, never invoke the remote function again.
func (r *GPUJobReconciler) persistCall(ctx context.Context, j *api.GPUJob, id string) error {
	uid := j.UID
	journalErr := r.ledger(ctx, j, func(data map[string]string) error {
		key := "call." + string(uid)
		if prior := data[key]; prior != "" && prior != id {
			return fmt.Errorf("conflicting execution identity for %s", uid)
		}
		data[key] = id
		return nil
	})
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest api.GPUJob
		if err := r.Get(ctx, client.ObjectKeyFromObject(j), &latest); err != nil {
			return err
		}
		if latest.UID != uid || latest.Status.FinishedAt != nil ||
			(latest.Status.ProviderCallID != "" && latest.Status.ProviderCallID != id) {
			return fmt.Errorf("job identity changed while recording call for %s", uid)
		}
		latest.Status.ProviderCallID = id
		if err := r.status(ctx, &latest, provider.Submitted, "CallAccepted"); err != nil {
			return err
		}
		*j = latest
		return nil
	})
	return errors.Join(err, journalErr)
}

func (r *GPUJobReconciler) recover(ctx context.Context, j *api.GPUJob, b provider.Backend) error {
	if rb, ok := b.(provider.Recoverable); ok {
		ex, err := rb.Lookup(ctx, string(j.UID))
		if kerrors.IsNotFound(err) {
			if !j.DeletionTimestamp.IsZero() {
				return r.status(ctx, j, cancelled, "DeletedBeforeSubmission")
			}
			return r.launch(ctx, j, b)
		}
		if err != nil {
			return err
		}
		j.Status.ProviderCallID = ex.ID
		return r.observed(ctx, j, b, ex)
	}
	var id string
	err := r.ledger(ctx, j, func(data map[string]string) error {
		id = data["call."+string(j.UID)]
		return nil
	})
	if err != nil {
		return err
	}
	if id == "" && j.Status.Recovery != nil {
		id = j.Status.Recovery.CallID
	}
	if id != "" {
		return r.persistCall(ctx, j, id)
	}
	return r.status(ctx, j, unknown, "SubmissionUnconfirmed")
}

func (r *GPUJobReconciler) stopping(j *api.GPUJob) bool {
	if !j.DeletionTimestamp.IsZero() || j.Status.Phase == cancelling {
		return true
	}
	start := j.Status.SubmittedAt
	if j.Status.Provider == fakeName && j.Status.StartedAt != nil {
		start = j.Status.StartedAt
	}
	return start != nil && !r.Now().Before(start.Add(time.Duration(j.Spec.TimeoutSeconds)*time.Second))
}

func (r *GPUJobReconciler) stop(ctx context.Context, j *api.GPUJob, b provider.Backend) error {
	if j.Status.Phase == cancelling {
		return nil
	}
	if err := b.Cancel(ctx, j.Status.ProviderCallID); err != nil {
		return errors.Join(err, r.status(ctx, j, unknown, "CancellationUnconfirmed"))
	}
	return r.status(ctx, j, cancelling, "WaitingForStop")
}

func (r *GPUJobReconciler) poll(ctx context.Context, j *api.GPUJob, b provider.Backend) error {
	ex, err := b.Poll(ctx, j)
	if err == nil {
		return r.observed(ctx, j, b, ex)
	}
	if _, ok := b.(provider.Recoverable); ok && kerrors.IsNotFound(err) {
		return r.status(ctx, j, provider.Failed, "ExecutionMissing")
	}
	if r.stopping(j) {
		return r.stop(ctx, j, b)
	}
	return r.status(ctx, j, unknown, "InspectionFailed")
}

func (r *GPUJobReconciler) observed(ctx context.Context, j *api.GPUJob, b provider.Backend, ex provider.Execution) error {
	if !ex.Started.IsZero() {
		t := metav1.NewTime(ex.Started)
		j.Status.StartedAt = &t
	}
	switch ex.Phase {
	case provider.Succeeded:
		if t := j.Spec.Training; t != nil && (ex.Training == nil || ex.Training.Epochs != t.Epochs) {
			return r.status(ctx, j, provider.Failed, "InvalidTrainingResult")
		}
		j.Status.TrainingResult = ex.Training
		j.Status.Result = ex.Result
		return r.status(ctx, j, provider.Succeeded, "Completed")
	case provider.Failed, cancelled:
		if ex.Phase == cancelled || j.Status.Phase == cancelling {
			if !j.DeletionTimestamp.IsZero() {
				return r.status(ctx, j, cancelled, "Deleted")
			}
			return r.status(ctx, j, provider.Failed, "DeadlineExceeded")
		}
		return r.status(ctx, j, provider.Failed, ex.Reason)
	}
	if r.stopping(j) {
		return r.stop(ctx, j, b)
	}
	if ex.Phase == provider.Submitted {
		return r.status(ctx, j, provider.Submitted, "CallAccepted")
	}
	if ex.Phase == "Running" {
		return r.status(ctx, j, "Running", "ExecutionStarted")
	}
	return r.status(ctx, j, unknown, "UnexpectedResponse")
}

func (r *GPUJobReconciler) cleanup(ctx context.Context, j *api.GPUJob) error {
	if !controllerutil.ContainsFinalizer(j, finalizer) {
		return nil
	}
	if rb, ok := r.backend(j.Status.Provider).(provider.Recoverable); ok && j.Status.ProviderCallID != "" {
		if err := rb.Forget(ctx, j.Status.ProviderCallID); err != nil {
			return err
		}
	}
	if err := r.recordOutcome(ctx, j); err != nil {
		return err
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
	case provider.Succeeded, provider.Failed, cancelled:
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
	observability.Transition(j)
	ctrl.LoggerFrom(ctx).Info("GPUJob phase changed", "job", client.ObjectKeyFromObject(j).String(),
		"provider", j.Status.Provider, "callID", j.Status.ProviderCallID, "phase", phase, "reason", reason)
	return nil
}

package controller

import (
	"context"
	"time"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
	"brayanto.dev/gpu-bridge/internal/provider"
)

const (
	modalName = "modal"
	// Reserve five cents for the fixed 60s T4 run, startup, CPU, memory and scale-down.
	trialCents int64 = 5
)

func trialAllowance(maxSeconds int32) int64 {
	if maxSeconds > 120 {
		return 2 * trialCents
	}
	return trialCents
}

func reserveTrial(q *api.GPUQuota, uid string, now time.Time, cents int64) bool {
	month := now.UTC().Format("2006-01")
	if q.Status.BudgetMonth != month || q.Status.DebitsUSDCents == nil {
		q.Status.BudgetMonth = month
		q.Status.DebitsUSDCents = make(map[string]int64)
	}
	if debit, ok := q.Status.DebitsUSDCents[uid]; ok {
		return debit >= cents
	}
	remaining := q.Spec.MonthlyBudgetUSDCents
	for _, debit := range q.Status.DebitsUSDCents {
		remaining -= debit
	}
	if remaining < cents {
		return false
	}
	q.Status.DebitsUSDCents[uid] = cents
	return true
}

// Only the reconcile that persisted Submitting may spawn a paid call.
func (r *GPUJobReconciler) submitModal(ctx context.Context, j *api.GPUJob) error {
	var request *mnist.Request
	if t := j.Spec.Training; t != nil {
		request = &mnist.Request{Run: string(j.UID), SHA256: j.Status.DatasetSHA256, Epochs: t.Epochs}
	}
	ex, err := r.Modal.Submit(ctx, *j.Status.ResolvedWorkload.Modal, request)
	if err != nil {
		return r.status(ctx, j, "Unknown", "SubmissionUnconfirmed")
	}
	if ex.Phase == provider.Failed {
		return r.status(ctx, j, provider.Failed, ex.Reason)
	}
	if ex.ID == "" {
		return r.status(ctx, j, "Unknown", "SubmissionUnconfirmed")
	}
	j.Status.ProviderCallID = ex.ID
	return r.status(ctx, j, provider.Submitted, "CallAccepted")
}

func (r *GPUJobReconciler) monitorModal(ctx context.Context, j *api.GPUJob) error {
	id := j.Status.ProviderCallID
	if id == "" || j.Status.SubmittedAt == nil {
		return r.status(ctx, j, "Unknown", "SubmissionUnconfirmed")
	}
	if r.Modal == nil {
		return r.status(ctx, j, "Unknown", "ModalDisabled")
	}
	format := "matmul" // Calls admitted before the catalog only ran the benchmark.
	if w := j.Status.ResolvedWorkload; w != nil && w.Modal != nil {
		format = w.Modal.ResultFormat
	}
	ex, err := r.Modal.Inspect(ctx, id, format)
	if err != nil {
		return r.status(ctx, j, "Unknown", "InspectionFailed")
	}
	switch ex.Phase {
	case provider.Succeeded:
		if format == mnist.Format && (ex.Training == nil || j.Spec.Training == nil || ex.Training.Epochs != j.Spec.Training.Epochs) {
			return r.status(ctx, j, provider.Failed, "InvalidTrainingResult")
		}
		j.Status.TrainingResult = ex.Training
		j.Status.Result = ex.Result
		return r.status(ctx, j, provider.Succeeded, "Completed")
	case provider.Failed:
		if j.Status.Phase == cancelling && j.DeletionTimestamp.IsZero() {
			return r.status(ctx, j, provider.Failed, "DeadlineExceeded")
		}
		return r.status(ctx, j, provider.Failed, ex.Reason)
	case provider.Submitted:
		if j.Status.Phase == cancelling {
			return nil
		}
		deadline := j.Status.SubmittedAt.Add(time.Duration(j.Spec.TimeoutSeconds) * time.Second)
		if !j.DeletionTimestamp.IsZero() || !r.Now().Before(deadline) {
			if err := r.Modal.Cancel(ctx, id); err != nil {
				return err
			}
			return r.status(ctx, j, cancelling, "WaitingForStop")
		}
		return r.status(ctx, j, provider.Submitted, "CallAccepted")
	default:
		return r.status(ctx, j, "Unknown", "UnexpectedResponse")
	}
}

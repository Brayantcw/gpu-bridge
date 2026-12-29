package provider

import (
	"context"
	"time"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

// Backend calls are scoped to an immutable admitted job. A failed Launch
// without a definitive result must not be retried on a non-recoverable backend.
type Backend interface {
	Launch(context.Context, *api.GPUJob) (Execution, error)
	Poll(context.Context, *api.GPUJob) (Execution, error)
	Cancel(context.Context, string) error
}

type InputVerifier interface {
	VerifyInputs(context.Context, *api.GPUJob) error
}

// Recoverable providers guarantee idempotent launch and authoritative UID lookup.
type Recoverable interface {
	Backend
	Lookup(context.Context, string) (Execution, error)
	Forget(context.Context, string) error
}

type Execution struct {
	ID       string
	Started  time.Time
	Phase    string
	Reason   string
	Result   *api.BenchmarkResult
	Training *api.TrainingResult
}

func (f Fake) Launch(ctx context.Context, j *api.GPUJob) (Execution, error) {
	return f.Submit(ctx, string(j.UID))
}

func (f Fake) Poll(ctx context.Context, j *api.GPUJob) (Execution, error) {
	return f.Inspect(ctx, j.Status.ProviderCallID)
}

func TrainingRequest(j *api.GPUJob) *mnist.Request {
	t := j.Spec.Training
	if t == nil {
		return nil
	}
	req := &mnist.Request{Run: string(j.UID), SHA256: j.Status.DatasetSHA256, Epochs: t.Epochs,
		FileName: j.Status.DatasetFile, Parameters: t.Parameters, ResumeRun: j.Status.ResumeRun}
	if policy := j.Status.ResolvedWorkload.Modal.Training; policy != nil {
		req.PackageSHA256 = policy.PackageSHA256
	}
	return req
}

func (m Modal) Launch(ctx context.Context, j *api.GPUJob) (Execution, error) {
	return m.Submit(ctx, *j.Status.ResolvedWorkload.Modal, TrainingRequest(j))
}

func (m Modal) Poll(ctx context.Context, j *api.GPUJob) (Execution, error) {
	format := "matmul"
	if w := j.Status.ResolvedWorkload; w != nil && w.Modal != nil {
		format = w.Modal.ResultFormat
	}
	return m.Inspect(ctx, j.Status.ProviderCallID, format)
}

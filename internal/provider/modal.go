package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	modal "github.com/modal-labs/modal-client/go"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

const (
	Submitted = "Submitted"
	Failed    = "Failed"
	Succeeded = "Succeeded"
)

type Modal struct {
	Client *modal.Client
}

// VerifyInputs calls a CPU-only function in the same release, before spawning
// the GPU function. A failed preflight never authorizes execution.
func (m Modal) VerifyInputs(ctx context.Context, j *api.GPUJob) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	target := j.Status.ResolvedWorkload.Modal
	fn, err := m.Client.Functions.FromName(ctx, target.App, "verify_inputs", &modal.FunctionFromNameParams{Version: int(target.Version)})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(TrainingRequest(j))
	if err != nil {
		return err
	}
	result, err := fn.Remote(ctx, []any{string(raw)}, nil)
	if err != nil {
		return err
	}
	if result != "verified" {
		return errors.New("input validation unavailable")
	}
	return nil
}

func (m Modal) Submit(ctx context.Context, target api.ModalTarget, request *mnist.Request) (Execution, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	fn, err := m.Client.Functions.FromName(ctx, target.App, target.Function,
		&modal.FunctionFromNameParams{Version: int(target.Version)})
	if err != nil {
		// Lookup failed before any invocation was attempted.
		return Execution{Phase: Failed, Reason: "FunctionLookupFailed"}, nil
	}
	var args []any
	if request != nil {
		data, err := json.Marshal(request)
		if err != nil {
			return Execution{Phase: Failed, Reason: "InvalidTrainingSpec"}, nil
		}
		args = []any{string(data)}
	}
	call, err := fn.Spawn(ctx, args, nil)
	if err != nil {
		return Execution{}, err
	}
	return Execution{ID: call.FunctionCallID, Phase: Submitted}, nil
}

func (m Modal) Inspect(ctx context.Context, id, format string) (Execution, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	call, err := m.Client.FunctionCalls.FromID(ctx, id, nil)
	if err != nil {
		return Execution{}, err
	}
	zero := time.Duration(0)
	value, err := call.Get(ctx, &modal.FunctionCallGetParams{Timeout: &zero})
	if err == nil && (format == mnist.Format || format == mnist.Reviewed) {
		result := mnist.ParseReport(value, format)
		if result == nil {
			return Execution{Phase: Failed, Reason: "InvalidTrainingResult"}, nil
		}
		return Execution{Phase: Succeeded, Training: result}, nil
	}
	if err == nil && format == "discard" {
		return Execution{Phase: Succeeded}, nil
	}
	return modalResult(value, err)
}

func modalResult(value any, err error) (Execution, error) {
	// In this SDK a poll timeout also matches FunctionTimeoutError. Check it first.
	switch {
	case errors.As(err, &modal.TimeoutError{}):
		return Execution{Phase: Submitted}, nil
	case errors.As(err, &modal.FunctionTimeoutError{}):
		return Execution{Phase: Failed, Reason: "FunctionTimedOut"}, nil
	case errors.As(err, &modal.RemoteError{}), errors.As(err, &modal.InternalFailure{}):
		return Execution{Phase: Failed, Reason: "RemoteFailure"}, nil
	case err != nil:
		return Execution{}, err
	}
	raw, ok := value.(string)
	var result api.BenchmarkResult
	if !ok || len(raw) > 1024 || json.Unmarshal([]byte(raw), &result) != nil ||
		!strings.Contains(result.Device, "T4") || !result.Correct || result.ComputeMicros <= 0 {
		return Execution{Phase: Failed, Reason: "InvalidBenchmarkResult"}, nil
	}
	return Execution{Phase: Succeeded, Result: &result}, nil
}

func (m Modal) Cancel(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	call, err := m.Client.FunctionCalls.FromID(ctx, id, nil)
	if err != nil {
		return err
	}
	return call.Cancel(ctx, &modal.FunctionCallCancelParams{TerminateContainers: true})
}

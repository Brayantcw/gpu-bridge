package provider

import (
	"context"
	"testing"

	modal "github.com/modal-labs/modal-client/go"
)

func TestModalResult(t *testing.T) {
	pending, err := modalResult(nil, modal.TimeoutError{})
	if err != nil || pending.Phase != Submitted {
		t.Fatal("poll timeout must stay submitted")
	}
	failed, err := modalResult(nil, modal.FunctionTimeoutError{})
	if err != nil || failed.Phase != Failed {
		t.Fatal("execution deadline must be terminal")
	}
	if _, err := modalResult(nil, context.DeadlineExceeded); err == nil {
		t.Fatal("transport failure cannot confirm completion")
	}
	for _, raw := range []string{`{"device":"A10","correct":true,"computeMicros":1}`, `{"device":"Tesla T4","correct":false,"computeMicros":1}`} {
		got, err := modalResult(raw, nil)
		if err != nil || got.Phase != Failed {
			t.Fatal("accepted unexpected benchmark result")
		}
	}
	got, err := modalResult(`{"device":"Tesla T4","correct":true,"computeMicros":53}`, nil)
	if err != nil || got.Phase != Succeeded || got.Result.ComputeMicros != 53 {
		t.Fatal("lost valid benchmark result")
	}
}

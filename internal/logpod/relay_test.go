package logpod

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	modal "github.com/modal-labs/modal-client/go"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

func TestOverlappingLogPolls(t *testing.T) {
	var buf bytes.Buffer
	cursor := time.Unix(1, 0)
	entries := func(yield func(modal.LogEntry, error) bool) {
		for _, text := range []string{"Traceback", ":\n"} {
			if !yield(modal.LogEntry{Timestamp: time.Unix(2, 0), Message: text}, nil) {
				return
			}
		}
	}
	for range 2 {
		if err := forwardEntries(entries, json.NewEncoder(&buf), &cursor); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(buf.String(), "Traceback") != 1 || strings.Count(buf.String(), `:\n`) != 1 {
		t.Fatalf("dropped or repeated a fragment: %s", buf.String())
	}
}

func TestPrintPreservesTracebackAndExitCode(t *testing.T) {
	var in, out, stderr bytes.Buffer
	enc := json.NewEncoder(&in)
	for _, f := range []frame{
		{Text: "starting\n"},
		{Text: `{"final":"Succeeded"}` + "\n", Stderr: true},
		{Text: "ValueError: ", Stderr: true},
		{Text: "invalid input\n", Stderr: true},
		{Final: "Failed"},
	} {
		if err := enc.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	if Print(&in, &out, &stderr) != 1 || out.String() != "starting\n" || !strings.HasSuffix(stderr.String(), "ValueError: invalid input\n") {
		t.Fatalf("unexpected relay output: %q %q", out.String(), stderr.String())
	}
}

func TestJobOwnedPodAndTerminalReplay(t *testing.T) {
	now := metav1.Now()
	j := &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Name: "example", UID: "job-id", Namespace: "team"},
		Status: api.GPUJobStatus{Phase: "Succeeded", FinishedAt: &now, Provider: "fake", ProviderCallID: "fake-1"}}
	p := pod(j, "test-image")
	if !metav1.IsControlledBy(p, j) || p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken ||
		len(p.Spec.Containers[0].Env) != 0 || len(p.Spec.Volumes) != 0 {
		t.Fatal("expected job ownership and credential-free pod")
	}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(j).Build()
	r := Reconciler{Client: c}
	var in, out bytes.Buffer
	if err := r.forward(t.Context(), j, json.NewEncoder(&in)); err != nil {
		t.Fatal(err)
	}
	if Print(&in, &out, &out) != 0 || !strings.Contains(out.String(), "Succeeded") {
		t.Fatal(out.String())
	}
}

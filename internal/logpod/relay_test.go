package logpod

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	modal "github.com/modal-labs/modal-client/go"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const (
	exampleJob = "example"
	simulated  = "fake"
)

func TestOverlappingLogPolls(t *testing.T) {
	var buf bytes.Buffer
	cursor := time.Unix(1, 0)
	entries := func(yield func(modal.LogEntry, error) bool) {
		for _, text := range []string{"Traceback", ":\n"} {
			if !yield(modal.LogEntry{Timestamp: time.Unix(2, 0), Message: text, Source: modal.LogSourceStderr}, nil) {
				return
			}
		}
		yield(modal.LogEntry{Timestamp: time.Unix(2, 0), Message: "sample", Source: modal.LogSourceStdout}, nil)
	}
	var observed string
	for range 2 {
		if err := forwardEntries(entries, json.NewEncoder(&buf), &cursor, func(s string) { observed += s }); err != nil {
			t.Fatal(err)
		}
	}
	if observed != "sample" || strings.Count(buf.String(), "Traceback") != 1 || strings.Count(buf.String(), `:\n`) != 1 {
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

func relayFixture(end metav1.Time) *api.GPUJob {
	return &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Name: exampleJob, UID: "job-id", Namespace: "team"},
		Status: api.GPUJobStatus{Phase: "Succeeded", FinishedAt: &end, Provider: simulated, ProviderCallID: "fake-1",
			ResolvedWorkload: &api.GPUWorkloadSpec{Provider: simulated}}}
}

func TestJobOwnedPodAndTerminalReplay(t *testing.T) {
	j := relayFixture(metav1.Now())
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

func TestRelayPolicy(t *testing.T) {
	j := &api.GPUJob{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"bridge.brayanto.dev/replay-logs": "true"}},
		Status: api.GPUJobStatus{Provider: "modal", ProviderCallID: "call-id"}}
	r := Reconciler{Modal: &modal.Client{}, Targets: map[string][]string{"demo": {"safe"}}}
	if r.allowed(j) {
		t.Fatal("replay must not bypass a missing policy snapshot")
	}
	j.Status.ResolvedWorkload = &api.GPUWorkloadSpec{Provider: "modal", Modal: &api.ModalTarget{App: "demo", Function: "other"}}
	if r.allowed(j) {
		t.Fatal("unexpected target allowed")
	}
	j.Status.ResolvedWorkload.Modal.Function = "safe"
	if !r.allowed(j) {
		t.Fatal("reviewed target denied")
	}
	j.Status.ResolvedWorkload.DisableLogRelay = true
	if r.allowed(j) {
		t.Fatal("replay must not override a disabled workload")
	}
}

func TestRelayUpgrade(t *testing.T) {
	j := relayFixture(metav1.Now())
	p := pod(j, "trusted:v1")
	r := Reconciler{Image: "trusted:v2", PreviousImages: []string{"trusted:v1"}}
	if !r.trustedPod(p, j) {
		t.Fatal("upgrade stranded compatible relay")
	}
	p.Spec.ServiceAccountName = "default"
	if r.trustedPod(p, j) {
		t.Fatal("accepted default account for a new relay")
	}
	delete(p.Annotations, protocol)
	if !r.trustedPod(p, j) {
		t.Fatal("upgrade stranded pre-split relay")
	}
	p.Spec.Containers[0].Image = "unapproved"
	if r.trustedPod(p, j) {
		t.Fatal("accepted unexpected image")
	}
	p.Spec.Containers[0].Image = r.Image
	p.Spec.Containers[0].Command = []string{"/other"}
	if r.trustedPod(p, j) {
		t.Fatal("accepted unexpected command")
	}
}

func TestDeadlineReplayIsBounded(t *testing.T) {
	j := relayFixture(metav1.Now())
	original := pod(j, "operator:v1")
	original.Status = core.PodStatus{Phase: core.PodFailed, Reason: "DeadlineExceeded"}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(j, original).Build()
	r := Reconciler{Client: c, Image: "operator:v1"}
	for range 2 {
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(j)}); err != nil {
			t.Fatal(err)
		}
	}
	var pods core.PodList
	if err := c.List(t.Context(), &pods); err != nil || len(pods.Items) != 2 {
		t.Fatalf("expected original plus one replay: %v", err)
	}
}

func TestOldJobDoesNotRecreateRelay(t *testing.T) {
	end := metav1.NewTime(time.Now().Add(-time.Hour))
	j := relayFixture(end)
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r := Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(j).Build(), Image: "trusted:v1"}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(j)}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var pods core.PodList
	if err := r.List(t.Context(), &pods); err != nil || len(pods.Items) != 0 {
		t.Fatalf("unexpected replay: %v, %v", pods.Items, err)
	}
	j.Annotations = map[string]string{"bridge.brayanto.dev/replay-logs": "true"}
	if err := r.Update(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	p := pod(j, r.Image)
	p.UID = "relay-id"
	p.Status.Phase = core.PodRunning
	if err := r.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	r.completed = cache.NewLRUExpireCache(1)
	r.completed.Add(p.UID, true, time.Minute)
	if result, err := r.Reconcile(t.Context(), req); err != nil || !result.IsZero() {
		t.Fatalf("attempted to reattach after terminal frame: %v, %v", result, err)
	}
}

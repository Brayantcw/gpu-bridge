package logpod

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	core "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	typed "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/remotecommand"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/observability"
)

// Frames keep untrusted Python output separate from the terminal job status.
type frame struct {
	Text   string `json:"text,omitempty"`
	Stderr bool   `json:"stderr,omitempty"`
	Final  string `json:"final,omitempty"`
}

func Print(in io.Reader, out, stderr io.Writer) int {
	decoder := json.NewDecoder(in)
	for {
		var f frame
		if err := decoder.Decode(&f); err != nil {
			_, _ = fmt.Fprintln(stderr, "[gpu-bridge] log connection closed")
			return 1
		}
		w := out
		if f.Stderr {
			w = stderr
		}
		if _, err := io.WriteString(w, f.Text); err != nil {
			return 1
		}
		if f.Final != "" {
			if f.Final == "Succeeded" {
				return 0
			}
			return 1
		}
	}
}

func (r *Reconciler) attach(ctx context.Context, j *api.GPUJob, p *core.Pod) error {
	kube, err := typed.NewForConfig(r.Config)
	if err != nil {
		return err
	}
	req := kube.RESTClient().Post().Namespace(p.Namespace).Resource("pods").Name(p.Name).SubResource("attach").
		VersionedParams(&core.PodAttachOptions{Container: containerName, Stdin: true, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	exec, err := remotecommand.NewWebSocketExecutor(r.Config, http.MethodGet, req.URL().String())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, (time.Duration(j.Spec.TimeoutSeconds)+120)*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := r.forward(ctx, j, json.NewEncoder(writer))
		_ = writer.CloseWithError(err)
		done <- err
		if err != nil {
			cancel()
		}
	}()
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: reader, Stdout: io.Discard, Stderr: io.Discard})
	cancel()
	_ = reader.Close()
	forwardErr := <-done
	if forwardErr != nil && (err == nil || err == context.Canceled) {
		return forwardErr
	}
	return err
}

func (r *Reconciler) forward(ctx context.Context, j *api.GPUJob, enc *json.Encoder) error {
	if !r.allowed(j) {
		return nil
	}
	defer observability.EndLog(j.Namespace, string(j.UID))
	observe := func(message string) {
		observability.ObserveLog(j.Namespace, string(j.UID), message)
	}
	info := fmt.Sprintf("[gpu-bridge] job=%s provider=%s call=%s\n", j.Name, j.Status.Provider, j.Status.ProviderCallID)
	if err := enc.Encode(frame{Text: info}); err != nil {
		return err
	}
	var call *modal.FunctionCall
	if j.Status.Provider == "modal" {
		var err error
		call, err = r.Modal.FunctionCalls.FromID(ctx, j.Status.ProviderCallID, nil)
		if err != nil {
			return err
		}
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	since := j.CreationTimestamp.Time
	phase := ""
	for {
		var current api.GPUJob
		if err := r.Get(ctx, client.ObjectKeyFromObject(j), &current); err != nil {
			return err
		}
		if current.UID != j.UID || !r.allowed(&current) || current.Status.Provider != j.Status.Provider ||
			current.Status.ProviderCallID != j.Status.ProviderCallID {
			return nil
		}
		status := current.Status
		if call != nil {
			// Give the log backend time to ingest the last traceback after completion.
			if status.FinishedAt != nil && time.Since(status.FinishedAt.Time) < 5*time.Second {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					continue
				}
			}
			if err := fetch(ctx, call, enc, &since, observe); err != nil {
				return err
			}
		}
		if phase != status.Phase {
			phase = status.Phase
			f := frame{Text: fmt.Sprintf("[gpu-bridge] %s: %s\n", phase, status.Reason)}
			if status.FinishedAt != nil {
				f.Final = phase
			}
			if err := enc.Encode(f); err != nil {
				return err
			}
			if f.Final != "" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func fetch(ctx context.Context, call *modal.FunctionCall, enc *json.Encoder, since *time.Time, observe func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	start := *since
	entries, err := call.Logs.Fetch(ctx, &modal.FunctionCallLogFetchParams{Since: &start})
	if err != nil {
		return err
	}
	return forwardEntries(entries, enc, since, observe)
}

func forwardEntries(entries iter.Seq2[modal.LogEntry, error], enc *json.Encoder, since *time.Time, observe func(string)) error {
	// Modal may return the boundary entry again. Compare against the previous
	// poll, not the previous entry: traceback fragments can share a timestamp.
	start := *since
	for entry, err := range entries {
		if err != nil {
			return err
		}
		if entry.Timestamp.Before(start) {
			continue
		}
		if err := enc.Encode(frame{Text: entry.Message, Stderr: entry.Source == modal.LogSourceStderr}); err != nil {
			return err
		}
		if entry.Source == modal.LogSourceStdout {
			observe(entry.Message)
		}
		if !entry.Timestamp.Before(*since) {
			*since = entry.Timestamp.Add(time.Nanosecond)
		}
	}
	return nil
}

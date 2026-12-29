package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/spf13/pflag"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "status", "wait", "recover", "reconcile-cost":
			return jobCommand(ctx, args)
		}
	}
	if len(args) > 0 && (args[0] == "dataset" || args[0] == "artifacts" || args[0] == "workload") {
		return storage(ctx, args)
	}
	flags := pflag.NewFlagSet("kubectl gpu logs", pflag.ContinueOnError)
	ns := flags.StringP("namespace", "n", "", "job namespace (defaults to current context)")
	kubeContext := flags.String("context", "", "kubeconfig context")
	follow := flags.BoolP("follow", "f", false, "stream new entries for an active call after the tail")
	tail := flags.Int("tail", 100, "number of recent entries (1-20000)")
	source := flags.String("source", "", "filter stdout, stderr or system")
	timestamps := flags.Bool("timestamps", false, "include UTC timestamps")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: kubectl gpu logs JOB [flags]\n"+jobUsage+"\n"+storageUsage)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 2 || flags.Arg(0) != "logs" {
		return errors.New("usage: kubectl gpu logs JOB [-n NAMESPACE] [-f] [--tail N] [--source stderr]")
	}
	if *tail < 1 || *tail > 20000 {
		return errors.New("--tail must be between 1 and 20000")
	}
	switch *source {
	case "", "stdout", "stderr", "system":
	default:
		return errors.New("--source must be stdout, stderr or system")
	}
	kube, namespace, err := kubeClient(*kubeContext, *ns)
	if err != nil {
		return err
	}
	var job api.GPUJob
	if err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: flags.Arg(1)}, &job); err != nil {
		return err
	}
	if job.Status.Provider != "modal" || job.Status.ProviderCallID == "" {
		return fmt.Errorf("GPUJob %s has no Modal call (phase=%s, reason=%s)", job.Name, job.Status.Phase, job.Status.Reason)
	}
	out := &logWriter{dest: os.Stdout, timestamps: *timestamps}
	params := modal.LogTailParams{Entries: *tail, Source: modal.LogSource(*source)}
	return logs(ctx, job.Status.ProviderCallID, params, *follow && job.Status.FinishedAt == nil, out)
}

func kubeClient(kubeContext, ns string) (client.Client, string, error) {
	cfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	if ns == "" {
		namespace, _, err := cfg.Namespace()
		if err != nil {
			return nil, "", err
		}
		ns = namespace
	}
	rest, err := cfg.ClientConfig()
	if err != nil {
		return nil, "", err
	}
	scheme := runtime.NewScheme()
	if err := core.AddToScheme(scheme); err != nil {
		return nil, "", err
	}
	if err := api.AddToScheme(scheme); err != nil {
		return nil, "", err
	}
	kube, err := client.New(rest, client.Options{Scheme: scheme})
	return kube, ns, err
}

func logs(ctx context.Context, id string, params modal.LogTailParams, follow bool, out *logWriter) error {
	if os.Getenv("MODAL_PROFILE") == "" {
		if err := os.Setenv("MODAL_PROFILE", "gpu-bridge"); err != nil {
			return err
		}
	}
	mc, err := modal.NewClient()
	if err != nil {
		return fmt.Errorf("initialize Modal (check MODAL_PROFILE and local credentials): %w", err)
	}
	defer mc.Close()
	call, err := mc.FunctionCalls.FromID(ctx, id, nil)
	if err != nil {
		return fmt.Errorf("open call %s: %w", id, err)
	}
	entries, err := call.Logs.Tail(ctx, &params)
	if err != nil {
		return err
	}
	count := 0
	for entry, err := range entries {
		if err != nil {
			return err
		}
		if err := out.write(entry); err != nil {
			return err
		}
		count++
	}
	if follow {
		stream, err := call.Logs.Stream(ctx, nil)
		if err != nil {
			return err
		}
		for entry, err := range stream {
			if err != nil {
				return err
			}
			if params.Source == "" || params.Source == entry.Source {
				if err := out.write(entry); err != nil {
					return err
				}
				count++
			}
		}
	}
	if count == 0 {
		fmt.Fprintln(os.Stderr, "No matching log entries retained for this call.")
	}
	return nil
}

type logWriter struct {
	dest       io.Writer
	timestamps bool
	partial    bool
}

func (w *logWriter) write(entry modal.LogEntry) error {
	// Python can emit a single traceback line in multiple writes.
	for part := range strings.SplitAfterSeq(entry.Message, "\n") {
		if part == "" {
			continue
		}
		if w.timestamps && !w.partial {
			stamp := entry.Timestamp.UTC().Format(time.RFC3339Nano)
			if _, err := fmt.Fprintf(w.dest, "%s [%s] ", stamp, entry.Source); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(w.dest, part); err != nil {
			return err
		}
		w.partial = !strings.HasSuffix(part, "\n")
	}
	return nil
}

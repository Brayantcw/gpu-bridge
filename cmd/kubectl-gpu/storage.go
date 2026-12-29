package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

const storageUsage = `kubectl gpu dataset ls [-n NAMESPACE]
kubectl gpu dataset push NAME MNIST.npz [-n NAMESPACE]
kubectl gpu dataset pull NAME FILE [-n NAMESPACE]
kubectl gpu artifacts pull JOB NEW_DIRECTORY [-n NAMESPACE]`

func storage(ctx context.Context, args []string) error {
	flags := pflag.NewFlagSet("kubectl gpu storage", pflag.ContinueOnError)
	ns := flags.StringP("namespace", "n", "", "job or dataset namespace")
	kubeContext := flags.String("context", "", "kubeconfig context")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, storageUsage); flags.PrintDefaults() }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}
	command := flags.Arg(0) + " " + flags.Arg(1)
	switch command {
	case "dataset ls":
		if flags.NArg() != 2 {
			return errors.New(storageUsage)
		}
	case "dataset push", "dataset pull", "artifacts pull":
		if flags.NArg() != 4 || len(validation.IsDNS1123Subdomain(flags.Arg(2))) != 0 {
			return errors.New(storageUsage)
		}
	default:
		return errors.New(storageUsage)
	}
	kube, namespace, err := kubeClient(*kubeContext, *ns)
	if err != nil {
		return err
	}
	if command == "dataset ls" {
		var list api.GPUDatasetList
		if err := kube.List(ctx, &list, client.InNamespace(namespace)); err != nil {
			return err
		}
		for _, d := range list.Items {
			fmt.Printf("%s\t%s\t%s\n", d.Name, d.Spec.Volume, d.Spec.SHA256)
		}
		return nil
	}
	key := client.ObjectKey{Namespace: namespace, Name: flags.Arg(2)}
	local, err := filepath.Abs(flags.Arg(3))
	if err != nil {
		return err
	}
	if command == "dataset push" {
		return push(ctx, kube, key, local)
	}
	if _, err := os.Lstat(local); !os.IsNotExist(err) {
		return fmt.Errorf("destination must be new: %s", local)
	}
	if command == "artifacts pull" {
		var job api.GPUJob
		if err := kube.Get(ctx, key, &job); err != nil {
			return err
		}
		if job.Status.ArtifactVolume != mnist.ModelVolume || job.Status.ArtifactPath != "/"+string(job.UID) {
			return errors.New("job has no MNIST artifact directory")
		}
		if err := volume(ctx, "get", mnist.ModelVolume, job.Status.ArtifactPath, local); err != nil {
			return err
		}
		if result := job.Status.TrainingResult; result != nil {
			return verifyFile(filepath.Join(local, "model.npz"), result.SHA256)
		}
		return nil
	}
	var dataset api.GPUDataset
	if err := kube.Get(ctx, key, &dataset); err != nil {
		return err
	}
	if dataset.Spec.Volume != mnist.DataVolume || dataset.Spec.SHA256 != mnist.Digest {
		return errors.New("unsupported dataset")
	}
	if err := volume(ctx, "get", mnist.DataVolume, "/"+mnist.Digest+".npz", local); err != nil {
		return err
	}
	return verifyFile(local, mnist.Digest)
}

func push(ctx context.Context, kube client.Client, key client.ObjectKey, local string) error {
	if err := verifyFile(local, mnist.Digest); err != nil {
		return err
	}
	var existing api.GPUDataset
	spec := api.GPUDatasetSpec{Volume: mnist.DataVolume, SHA256: mnist.Digest}
	if err := kube.Get(ctx, key, &existing); err == nil {
		if existing.Spec != spec {
			return errors.New("dataset name already registered with different data")
		}
		fmt.Println("Already registered:", key)
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	// Overwriting is safe only because this target is pinned to the official archive digest.
	if err := volume(ctx, "put", "--force", mnist.DataVolume, local, "/"+mnist.Digest+".npz"); err != nil {
		return err
	}
	meta := metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
	return kube.Create(ctx, &api.GPUDataset{ObjectMeta: meta, Spec: spec})
}

func verifyFile(path, digest string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return fmt.Errorf("SHA-256 mismatch for %s", path)
	}
	return nil
}

// The pinned Go SDK manages volumes but does not expose file transfers.
func volume(ctx context.Context, args ...string) error {
	profile := os.Getenv("MODAL_PROFILE")
	if profile == "" {
		profile = "gpu-bridge"
	}
	command := append([]string{"--from", "modal==1.7.1", "modal", "volume"}, args...)
	cmd := exec.CommandContext(ctx, "uvx", append(command, "--profile", profile)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

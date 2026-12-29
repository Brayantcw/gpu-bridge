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
	"regexp"

	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

const storageUsage = `kubectl gpu dataset ls [-n NAMESPACE]
kubectl gpu dataset push NAME FILE [--volume APPROVED_VOLUME] [--sha256 HEX] [-n NAMESPACE]
kubectl gpu dataset pull NAME NEW_FILE [--volume APPROVED_VOLUME] [-n NAMESPACE]
kubectl gpu artifacts pull JOB NEW_DIRECTORY [-n NAMESPACE]
kubectl gpu workload package SOURCE NEW_DIRECTORY --name NAME-v1 --data-volume NAME
    --model-volume NAME --dataset-sha256 HEX [--parameter KEY]`

const (
	datasetPush = "dataset push"
	datasetPull = "dataset pull"
)

var (
	volumeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	digestHex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	baseName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,199}$`)
)

func storage(ctx context.Context, args []string) error {
	if len(args) >= 2 && args[0] == "workload" && args[1] == "package" {
		return packageWorkload(ctx, args[2:])
	}
	flags := pflag.NewFlagSet("kubectl gpu storage", pflag.ContinueOnError)
	ns := flags.StringP("namespace", "n", "", "job or dataset namespace")
	kubeContext := flags.String("context", "", "kubeconfig context")
	approved := flags.String("volume", "", "approved dataset volume (defaults to public MNIST only)")
	expected := flags.String("sha256", "", "require this digest before upload")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, storageUsage); flags.PrintDefaults() }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}
	command := flags.Arg(0) + " " + flags.Arg(1)
	datasetTransfer := command == datasetPush || command == datasetPull
	if flags.Changed("volume") && (!volumeName.MatchString(*approved) || !datasetTransfer) ||
		flags.Changed("sha256") && (command != datasetPush || !digestHex.MatchString(*expected)) {
		return errors.New(storageUsage)
	}
	switch command {
	case "dataset ls":
		if flags.NArg() != 2 {
			return errors.New(storageUsage)
		}
	case datasetPush, datasetPull, "artifacts pull":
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
	if command == datasetPush {
		return push(ctx, kube, key, local, *approved, *expected)
	}
	if command == "artifacts pull" {
		var job api.GPUJob
		if err := kube.Get(ctx, key, &job); err != nil {
			return err
		}
		return pullArtifacts(ctx, &job, local)
	}
	var dataset api.GPUDataset
	if err := kube.Get(ctx, key, &dataset); err != nil {
		return err
	}
	return pullDataset(ctx, dataset.Spec, local, *approved)
}

func pullDataset(ctx context.Context, spec api.GPUDatasetSpec, local, approved string) error {
	if spec.FileName == "" {
		spec.FileName = spec.SHA256 + ".npz"
	}
	if approved == "" {
		approved = mnist.DataVolume
	}
	if spec.Volume != approved || approved == mnist.ModelVolume ||
		!digestHex.MatchString(spec.SHA256) || !baseName.MatchString(spec.FileName) ||
		spec.Volume == mnist.DataVolume && (spec.SHA256 != mnist.Digest || spec.FileName != mnist.Digest+".npz") {
		return errors.New("invalid dataset or missing matching --volume")
	}
	return publish(local, func(path string) error {
		if err := volume(ctx, "get", spec.Volume, "/"+spec.FileName, path); err != nil {
			return err
		}
		return verifyFile(path, spec.SHA256)
	})
}

func datasetSpec(local, approved, expected string) (api.GPUDatasetSpec, error) {
	var spec api.GPUDatasetSpec
	digest, err := fileDigest(local)
	if err != nil {
		return spec, err
	}
	if expected != "" && expected != digest {
		return spec, errors.New("dataset SHA-256 mismatch")
	}
	if approved == "" || approved == mnist.DataVolume {
		if digest != mnist.Digest {
			return spec, errors.New("expected public MNIST digest; specify --volume for other datasets")
		}
		return api.GPUDatasetSpec{Volume: mnist.DataVolume, SHA256: digest}, nil
	}
	name := digest + filepath.Ext(local)
	if !volumeName.MatchString(approved) || approved == mnist.ModelVolume || !baseName.MatchString(name) {
		return spec, errors.New("invalid data volume or file extension")
	}
	return api.GPUDatasetSpec{Volume: approved, SHA256: digest, FileName: name}, nil
}

func push(ctx context.Context, kube client.Client, key client.ObjectKey, local, approved, expected string) error {
	spec, err := datasetSpec(local, approved, expected)
	if err != nil {
		return err
	}
	fmt.Println("SHA-256:", spec.SHA256)
	var existing api.GPUDataset
	registered := false
	if err := kube.Get(ctx, key, &existing); err == nil {
		if existing.Spec != spec {
			return errors.New("dataset name already registered with different data")
		}
		registered = true
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	// Only replace a content-addressed path, including after a failed registration.
	name := spec.FileName
	if name == "" {
		name = spec.SHA256 + ".npz"
	}
	if err := volume(ctx, "put", "--force", spec.Volume, local, "/"+name); err != nil {
		return err
	}
	if err := verifyFile(local, spec.SHA256); err != nil {
		return err
	}
	if registered {
		return nil
	}
	meta := metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
	return kube.Create(ctx, &api.GPUDataset{ObjectMeta: meta, Spec: spec})
}

func verifyFile(path, digest string) error {
	actual, err := fileDigest(path)
	if err != nil {
		return err
	}
	if actual != digest {
		return fmt.Errorf("SHA-256 mismatch for %s", path)
	}
	return nil
}

func fileDigest(path string) (string, error) {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// The pinned Go SDK manages volumes but does not expose file transfers.
func volume(ctx context.Context, args ...string) error {
	const cli = "modal"
	profile := os.Getenv("MODAL_PROFILE")
	if profile == "" {
		profile = "gpu-bridge"
	}
	command := append([]string{"--from", cli + "==1.7.1", cli, "volume"}, args...)
	cmd := exec.CommandContext(ctx, "uvx", append(command, "--profile", profile)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

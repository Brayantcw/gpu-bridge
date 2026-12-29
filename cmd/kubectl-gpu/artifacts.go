package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

var jobUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type artifactManifest struct {
	Version       int               `json:"version"`
	Run           string            `json:"run"`
	DatasetSHA256 string            `json:"datasetSHA256"`
	PackageSHA256 string            `json:"packageSHA256"`
	Model         string            `json:"model"`
	Files         map[string]string `json:"files"`
}

// Stage beside the destination, so even a directory appears in one rename.
func publish(local string, download func(string) error) error {
	if _, err := os.Lstat(local); !os.IsNotExist(err) {
		return fmt.Errorf("destination must be new: %s", local)
	}
	staging, err := os.MkdirTemp(filepath.Dir(local), ".gpu-download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	path := filepath.Join(staging, "payload")
	if err := download(path); err != nil {
		return err
	}
	if _, err := os.Lstat(local); !os.IsNotExist(err) {
		return fmt.Errorf("destination must be new: %s", local)
	}
	return os.Rename(path, local)
}

func pullArtifacts(ctx context.Context, job *api.GPUJob, local string) error {
	s := job.Status
	run := string(job.UID)
	r := s.TrainingResult
	if s.Phase != "Succeeded" || r == nil || !digestHex.MatchString(r.SHA256) ||
		!jobUID.MatchString(run) || s.ArtifactPath != "/"+run || !volumeName.MatchString(s.ArtifactVolume) {
		return errors.New("missing completed training result; partial artifacts cannot be verified")
	}
	pkg := ""
	if w := s.ResolvedWorkload; w != nil && w.Modal != nil && w.Modal.ResultFormat == mnist.Reviewed {
		p := w.Modal.Training
		if p == nil || p.ModelVolume != s.ArtifactVolume || p.DatasetSHA256 != s.DatasetSHA256 ||
			!digestHex.MatchString(s.DatasetSHA256) || !digestHex.MatchString(p.PackageSHA256) ||
			!digestHex.MatchString(r.ManifestSHA256) {
			return errors.New("artifact location or result does not match training policy")
		}
		pkg = p.PackageSHA256
	} else if s.ArtifactVolume != mnist.ModelVolume || s.DatasetSHA256 != mnist.Digest {
		return errors.New("unsupported artifact source")
	}
	return publish(local, func(dir string) error {
		if r.ManifestSHA256 == "" {
			// Legacy MNIST reports pin only the model. Rebuild metrics from trusted status.
			if err := os.Mkdir(dir, 0700); err != nil {
				return err
			}
			model := filepath.Join(dir, "model.npz")
			if err := volume(ctx, "get", s.ArtifactVolume, s.ArtifactPath+"/model.npz", model); err != nil {
				return err
			}
			if err := verifyFile(model, r.SHA256); err != nil {
				return err
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "metrics.json"), raw, 0600)
		}
		if err := volume(ctx, "get", s.ArtifactVolume, s.ArtifactPath, dir); err != nil {
			return err
		}
		return verifyArtifacts(dir, run, s.DatasetSHA256, pkg, r)
	})
}

func verifyArtifacts(dir, run, dataset, pkg string, result *api.TrainingResult) error {
	path := filepath.Join(dir, "manifest.json")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return errors.New("missing or invalid artifact manifest")
	}
	if err := verifyFile(path, result.ManifestSHA256); err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m artifactManifest
	if json.Unmarshal(raw, &m) != nil || m.Version != 1 || m.Run != run ||
		m.DatasetSHA256 != dataset || m.PackageSHA256 != pkg || len(m.Files) > 128 ||
		m.Model == "metrics.json" || m.Files[m.Model] != result.SHA256 || m.Files["metrics.json"] == "" {
		return errors.New("invalid artifact manifest or training result mismatch")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != len(m.Files)+1 {
		return errors.New("incomplete or unexpected artifact files")
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "manifest.json" {
			continue
		}
		if !baseName.MatchString(name) || !digestHex.MatchString(m.Files[name]) {
			return fmt.Errorf("invalid or unlisted artifact: %q", name)
		}
		if err := verifyFile(filepath.Join(dir, name), m.Files[name]); err != nil {
			return err
		}
	}
	return nil
}

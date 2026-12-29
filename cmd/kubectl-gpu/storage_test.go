package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

func storageDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", ".storage-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestDatasetSpec(t *testing.T) {
	path := filepath.Join(storageDir(t), "pairs.csv")
	if err := os.WriteFile(path, []byte("x,y"), 0600); err != nil {
		t.Fatal(err)
	}
	spec, err := datasetSpec(path, "approved", "")
	if err != nil || spec.Volume != "approved" || spec.FileName != spec.SHA256+".csv" {
		t.Fatalf("unexpected registration: %+v (%v)", spec, err)
	}
	for _, tc := range []struct{ volume, digest string }{{"", ""}, {"../volume", ""}, {"approved", "bad"}} {
		if _, err := datasetSpec(path, tc.volume, tc.digest); err == nil {
			t.Errorf("accepted invalid registration: %+v", tc)
		}
	}
}

func TestPublishAfterVerification(t *testing.T) {
	dir := storageDir(t)
	dest := filepath.Join(dir, "new")
	stop := errors.New("verification failed")
	err := publish(dest, func(path string) error {
		if err := os.WriteFile(path, []byte("partial"), 0600); err != nil {
			return err
		}
		return stop
	})
	entries, readErr := os.ReadDir(dir)
	if !errors.Is(err, stop) || readErr != nil || len(entries) != 0 {
		t.Fatalf("failed download was not discarded: %v, %v, %v", err, readErr, entries)
	}
	write := func(path string) error { return os.WriteFile(path, []byte("done"), 0600) }
	if err := publish(dest, write); err != nil {
		t.Fatal(err)
	}
	if err := publish(dest, write); err == nil {
		t.Fatal("overwrote existing destination")
	}
}

func TestVerifyAllArtifacts(t *testing.T) {
	dir := storageDir(t)
	write := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		hash, err := fileDigest(path)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	m := artifactManifest{Version: 1, Run: "run", Model: "model.bin", Files: map[string]string{
		"model.bin": write("model.bin", "weights"), "metrics.json": write("metrics.json", "{}"),
		"epoch.pt": write("epoch.pt", "checkpoint"),
	}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r := &api.TrainingResult{SHA256: m.Files[m.Model], ManifestSHA256: write("manifest.json", string(raw))}
	check := func() error { return verifyArtifacts(dir, "run", "", "", r) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	if err := verifyArtifacts(dir, "other", "", "", r); err == nil {
		t.Fatal("accepted another run")
	}
	write("epoch.pt", "tampered")
	if check() == nil {
		t.Fatal("accepted altered checkpoint")
	}
	write("epoch.pt", "checkpoint")
	write("unknown", "unlisted")
	if check() == nil {
		t.Fatal("accepted unlisted file")
	}
}

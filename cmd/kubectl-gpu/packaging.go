package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// Use the trusted runtime checkout, not the package itself, to build a release.
func packageWorkload(ctx context.Context, args []string) error {
	script := filepath.Join("workloads", "modal", "package_training.py")
	cmd := exec.CommandContext(ctx, "python3", append([]string{"-I", "-B", script}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

package downloader

import (
	"bytes"
	"context"
	"os/exec"
)

// CommandRunner executes external CLI binaries with isolated stdout and stderr capture.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout []byte, stderr []byte, err error)
}

// ExecRunner invokes OS processes and cleans up the full child process group on cancellation.
type ExecRunner struct{}

// Run executes name with args until completion or ctx cancellation.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	configureProcessGroup(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

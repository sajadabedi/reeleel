//go:build windows

package downloader

import "os/exec"

func configureProcessGroup(_ *exec.Cmd) {}

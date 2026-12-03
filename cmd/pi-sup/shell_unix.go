//go:build !windows

package main

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand runs command through sh in its own process group, so a timeout kills what the
// command started (a curl, a sleep) along with the shell.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return cmd
}

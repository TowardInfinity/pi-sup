//go:build !windows

package main

import (
	"context"
	"os/exec"
)

// shellCommand runs command through the user's shell, as `watch --all --exec` documents.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", command)
}

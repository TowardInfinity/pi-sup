//go:build windows

package main

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand runs command through cmd.exe. Go's argument quoting does not match how cmd.exe
// reads its command line, so the line is passed as is (os/exec docs); /S makes cmd.exe strip
// exactly the outer quotes and keep the rest of the command intact.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}
	return cmd
}

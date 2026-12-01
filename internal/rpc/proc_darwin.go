//go:build darwin

package rpc

import (
	"os/exec"
	"syscall"
)

// procAttr puts pi in its own process group so the whole tree can be signalled at once.
// (Pdeathsig is Linux-only, hence the separate file.)
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killTree kills pi and everything it spawned.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// processGroupAlive reports whether anything is left in pi's process group.
func processGroupAlive(pid int) bool { return syscall.Kill(-pid, 0) == nil }

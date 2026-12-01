//go:build linux

package rpc

import (
	"os/exec"
	"syscall"
)

// procAttr puts pi in its own process group so the whole tree can be signalled at once, and
// makes the child die with the daemon (Pdeathsig) instead of surviving as an orphan.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}

// killTree kills pi and everything it spawned.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// processGroupAlive reports whether anything is left in pi's process group.
func processGroupAlive(pid int) bool { return syscall.Kill(-pid, 0) == nil }

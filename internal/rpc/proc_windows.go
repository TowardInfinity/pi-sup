//go:build windows

package rpc

import (
	"os/exec"
	"syscall"
)

// CREATE_NO_WINDOW keeps pi from opening a console of its own: the daemon is detached and has no
// console to inherit, so without this Windows pops a visible window and a Ctrl+C cannot reach it.
const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | createNewProcessGroup,
	}
}

// killTree terminates pi. Windows has no process group kill that reaches grandchildren, so this
// is the process itself; a wrapper (pi.cmd) is killed with it via taskkill /T when available.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if tk, err := exec.LookPath("taskkill"); err == nil {
		_ = exec.Command(tk, "/T", "/F", "/PID", itoa(pid)).Run()
	}
	_ = cmd.Process.Kill()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// processGroupAlive is false on Windows. KillProcessGroup runs after pi has exited, and by then
// its PID can belong to an unrelated process: taskkill /T /F on it would kill a stranger's tree.
// Reaping pi's orphaned children properly needs a job object (KILL_ON_JOB_CLOSE).
func processGroupAlive(pid int) bool { return false }

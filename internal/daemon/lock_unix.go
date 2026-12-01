//go:build !windows

package daemon

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive, non-blocking lock on path. The kernel drops it when the process
// dies, so a crashed daemon never leaves a stale lock behind.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrAlreadyRunning
	}
	return f, nil
}

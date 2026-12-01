//go:build !windows

package main

import "syscall"

// detachAttr puts the daemon in its own session so it outlives the shell that started it.
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

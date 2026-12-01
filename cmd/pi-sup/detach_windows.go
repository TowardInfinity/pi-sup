//go:build windows

package main

import "syscall"

// DETACHED_PROCESS (0x8) plus CREATE_NEW_PROCESS_GROUP (0x200): no console, and Ctrl+C in the
// parent's console does not reach the daemon.
const (
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
)

func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: detachedProcess | createNewProcessGroup}
}

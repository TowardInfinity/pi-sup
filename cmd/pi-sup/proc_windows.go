//go:build windows

package main

import "syscall"

// pidAlive reports whether a process runs with this pid: one that has exited cannot be opened
// for querying, or reports an exit code other than STILL_ACTIVE.
func pidAlive(pid int) bool {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
	h, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

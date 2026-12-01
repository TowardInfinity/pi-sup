//go:build !windows

package rpc

import "os/exec"

// procTree is pi's process group on unix: Setpgid in procAttr made it, so there is nothing to
// attach after start.
type procTree struct{}

func (procTree) attach(*exec.Cmd)         {}
func (procTree) kill(cmd *exec.Cmd)       { killTree(cmd) }
func (procTree) alive(cmd *exec.Cmd) bool { return processGroupAlive(cmd.Process.Pid) }

//go:build windows

package rpc

import (
	"os/exec"
	"testing"
	"time"
	"unsafe"
)

// The kernel rejects SetInformationJobObject and QueryInformationJobObject when the size is
// wrong, and attach would then fail quietly into the taskkill fallback.
func TestJobStructSizesMatchWindows(t *testing.T) {
	if s := unsafe.Sizeof(jobExtendedLimit{}); s != 144 {
		t.Errorf("JOBOBJECT_EXTENDED_LIMIT_INFORMATION is %d bytes, want 144", s)
	}
	if s := unsafe.Sizeof(jobAccounting{}); s != 48 {
		t.Errorf("JOBOBJECT_BASIC_ACCOUNTING_INFORMATION is %d bytes, want 48", s)
	}
}

// A grandchild (ping, started by cmd) is in the job, so kill ends it with its parent.
func TestJobKillsGrandchildren(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "ping -n 60 127.0.0.1 >NUL")
	cmd.SysProcAttr = procAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var tree procTree
	tree.attach(cmd)
	if tree.job == 0 {
		_ = cmd.Process.Kill()
		t.Fatal("no job object")
	}
	time.Sleep(500 * time.Millisecond) // let cmd start ping
	if !tree.alive(cmd) {
		t.Fatal("job reports nothing alive while cmd runs")
	}
	tree.kill(cmd)
	_ = cmd.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for tree.alive(cmd) {
		if time.Now().After(deadline) {
			t.Fatal("ping outlived the job kill")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

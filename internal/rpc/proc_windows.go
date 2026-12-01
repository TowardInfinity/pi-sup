//go:build windows

package rpc

import (
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

// CREATE_NO_WINDOW keeps pi from opening a console of its own: the daemon is detached and has no
// console to inherit, so without this Windows pops a visible window and a Ctrl+C cannot reach it.
const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200

	processSetQuota  = 0x0100
	processTerminate = 0x0001

	jobObjectBasicAccountingInformation = 1
	jobObjectExtendedLimitInformation   = 9
	jobObjectLimitKillOnJobClose        = 0x2000
)

func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | createNewProcessGroup,
	}
}

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	createJobObject           = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject   = kernel32.NewProc("SetInformationJobObject")
	queryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	assignProcessToJobObject  = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject        = kernel32.NewProc("TerminateJobObject")
)

// The layouts of JOBOBJECT_EXTENDED_LIMIT_INFORMATION and JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
// Go lays these out as C does on amd64 and arm64.
type jobBasicLimit struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobExtendedLimit struct {
	Basic                 jobBasicLimit
	IoInfo                [6]uint64
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type jobAccounting struct {
	TotalUserTime, TotalKernelTime                       int64
	ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime   int64
	TotalPageFaultCount, TotalProcesses, ActiveProcesses uint32
	TotalTerminatedProcesses                             uint32
}

// procTree is a job object holding pi and everything it starts. KILL_ON_JOB_CLOSE ties the tree
// to the daemon: when the daemon exits for any reason, a crash or a kill included, Windows closes
// the handle and ends every process in the job. job is 0 when the job could not be made; kill
// then falls back to taskkill.
type procTree struct{ job syscall.Handle }

// attach puts pi in a new job. pi is already running, so a child it starts in the first
// microseconds escapes the job; pi is a node program and starts nothing that early.
func (t *procTree) attach(cmd *exec.Cmd) {
	job, _, _ := createJobObject.Call(0, 0)
	if job == 0 {
		return
	}
	info := jobExtendedLimit{Basic: jobBasicLimit{LimitFlags: jobObjectLimitKillOnJobClose}}
	ok, _, _ := setInformationJobObject.Call(job, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return
	}
	proc, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return
	}
	defer syscall.CloseHandle(proc)
	if ok, _, _ := assignProcessToJobObject.Call(job, uintptr(proc)); ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return
	}
	t.job = syscall.Handle(job)
}

// kill ends pi and everything in its job.
func (t *procTree) kill(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if t.job != 0 {
		_, _, _ = terminateJobObject.Call(uintptr(t.job), 1)
	} else if tk, err := exec.LookPath("taskkill"); err == nil {
		_ = exec.Command(tk, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	}
	_ = cmd.Process.Kill()
}

// alive reports whether any process is left in pi's job. Without a job it is false: pi's PID may
// belong to a stranger by now, and taskkill /T on it would end the stranger's tree.
func (t *procTree) alive(*exec.Cmd) bool {
	if t.job == 0 {
		return false
	}
	var acct jobAccounting
	ok, _, _ := queryInformationJobObject.Call(uintptr(t.job), jobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&acct)), unsafe.Sizeof(acct), 0)
	return ok != 0 && acct.ActiveProcesses > 0
}

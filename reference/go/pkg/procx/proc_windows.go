//go:build windows

package procx

import (
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	modKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW     = modKernel32.NewProc("CreateJobObjectW")
	procSetInfoJobObject     = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcToJob      = modKernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject   = modKernel32.NewProc("TerminateJobObject")
	procOpenProcess          = modKernel32.NewProc("OpenProcess")
	procGenerateConsoleCtrl  = modKernel32.NewProc("GenerateConsoleCtrlEvent")
)

const (
	jobObjectExtendedLimitInfo    = 9
	jobObjectLimitKillOnJobClose  = 0x00002000
	processAllAccess              = 0x001F0FFF
	createNewProcessGroup         = 0x00000200
	ctrlBreakEvent                = 1
)

type jobBasicLimitInformation struct {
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

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobExtendedLimitInformation struct {
	BasicLimitInformation jobBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type procGroupHandle struct {
	pid int
	job syscall.Handle
}

func configureProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNewProcessGroup,
	}
}

func attachProcGroup(cmd *exec.Cmd) *procGroupHandle {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	h := &procGroupHandle{pid: pid}

	jobHandle, _, _ := procCreateJobObjectW.Call(0, 0)
	if jobHandle == 0 {
		return h
	}

	var info jobExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r1, _, _ := procSetInfoJobObject.Call(
		jobHandle,
		uintptr(jobObjectExtendedLimitInfo),
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Sizeof(info)),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return h
	}

	procHandle, _, _ := procOpenProcess.Call(uintptr(processAllAccess), 0, uintptr(pid))
	if procHandle == 0 {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return h
	}
	defer syscall.CloseHandle(syscall.Handle(procHandle))

	a1, _, _ := procAssignProcToJob.Call(jobHandle, procHandle)
	if a1 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return h
	}

	h.job = syscall.Handle(jobHandle)
	return h
}

func (h *procGroupHandle) sendGraceful() {
	// Graceful termination on Windows is delivered by closing the child's stdin pipe
	// in procx.go so cooperative children observe stdin EOF while rogue children
	// ignoring stdin EOF escalate to TerminateJobObject after grace-ms.
}

func (h *procGroupHandle) sendHardKill() {
	if h == nil {
		return
	}
	if h.job != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(h.job), 137)
		return
	}
	if h.pid > 0 {
		procHandle, _, _ := procOpenProcess.Call(uintptr(processAllAccess), 0, uintptr(h.pid))
		if procHandle != 0 {
			_ = syscall.TerminateProcess(syscall.Handle(procHandle), 137)
			_ = syscall.CloseHandle(syscall.Handle(procHandle))
		}
	}
}

func (h *procGroupHandle) closeHandle() {
	if h != nil && h.job != 0 {
		_ = syscall.CloseHandle(h.job)
		h.job = 0
	}
}

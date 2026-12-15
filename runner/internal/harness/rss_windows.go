//go:build windows

package harness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winCreateSuspended          = 0x00000004
	winCreateUnicodeEnvironment = 0x00000400
	winJobObjectLimitKillClose  = 0x00002000
	winJobBasicAccountingInfo   = 1
	winJobExtendedLimitInfo     = 9
)

type winProcessMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

type winJobObjectBasicAccountingInfo struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

type winJobObjectBasicLimitInfo struct {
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

type winIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type winJobObjectExtendedLimitInfo struct {
	BasicLimitInformation winJobObjectBasicLimitInfo
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	modKernel32                 = syscall.NewLazyDLL("kernel32.dll")
	modPsapi                    = syscall.NewLazyDLL("psapi.dll")
	procCreateJobObjectW        = modKernel32.NewProc("CreateJobObjectW")
	procSetInfoJobObject        = modKernel32.NewProc("SetInformationJobObject")
	procQueryInfoJobObject      = modKernel32.NewProc("QueryInformationJobObject")
	procAssignProcessToJob      = modKernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = modKernel32.NewProc("TerminateJobObject")
	procResumeThread            = modKernel32.NewProc("ResumeThread")
	procK32GetProcessMemoryInfo = modKernel32.NewProc("K32GetProcessMemoryInfo")
	procPsapiGetProcessMemInfo  = modPsapi.NewProc("GetProcessMemoryInfo")
)

// RunProcess executes a child process on Windows using CreateProcess(CREATE_SUSPENDED),
// attaches a Job Object for clean process-tree timeout cleanup, and queries PeakWorkingSetSize
// directly on the retained process handle after exit (before CloseHandle) for exact Peak RSS.
func RunProcess(ctx context.Context, spec ProcessSpec) ProcessResult {
	if len(spec.Argv) == 0 {
		return ProcessResult{StartErr: fmt.Errorf("empty argv")}
	}

	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return ProcessResult{StartErr: err}
	}

	argv := make([]string, len(spec.Argv))
	copy(argv, spec.Argv)
	argv[0] = exePath

	// Batch scripts (.bat/.cmd) require cmd.exe /c under CreateProcessW.
	ext := strings.ToLower(filepath.Ext(exePath))
	if ext == ".bat" || ext == ".cmd" {
		comspec := os.Getenv("COMSPEC")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		resolvedCmd, err := resolveExecutable(comspec, "")
		if err != nil {
			return ProcessResult{StartErr: err}
		}
		exePath = resolvedCmd
		argv = append([]string{exePath, "/c"}, argv...)
	}

	if ctx.Err() != nil {
		return ProcessResult{TimedOut: true}
	}

	stdinR, stdinW, err := createNonInheritablePipe()
	if err != nil {
		return ProcessResult{StartErr: fmt.Errorf("create stdin pipe: %w", err)}
	}
	stdoutR, stdoutW, err := createNonInheritablePipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		return ProcessResult{StartErr: fmt.Errorf("create stdout pipe: %w", err)}
	}
	stderrR, stderrW, err := createNonInheritablePipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		stdoutR.Close()
		stdoutW.Close()
		return ProcessResult{StartErr: fmt.Errorf("create stderr pipe: %w", err)}
	}

	curProc, err := syscall.GetCurrentProcess()
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return ProcessResult{StartErr: fmt.Errorf("GetCurrentProcess: %w", err)}
	}

	appNamePtr, err := syscall.UTF16PtrFromString(exePath)
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return ProcessResult{StartErr: fmt.Errorf("encode executable path: %w", err)}
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(makeWindowsCmdLine(argv))
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return ProcessResult{StartErr: fmt.Errorf("encode command line: %w", err)}
	}

	var dirPtr *uint16
	if spec.WorkDir != "" {
		dirPtr, err = syscall.UTF16PtrFromString(spec.WorkDir)
		if err != nil {
			closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
			return ProcessResult{StartErr: fmt.Errorf("encode workdir: %w", err)}
		}
	}

	envUTF16 := createUTF16EnvBlock(buildEnvList(spec.Env, spec.UnsetEnv))
	var envPtr *uint16
	if len(envUTF16) > 0 {
		envPtr = &envUTF16[0]
	}

	// Lock ForkLock while creating inheritable child stdio handles and calling CreateProcess,
	// matching Go stdlib syscall.StartProcess so concurrent spawns cannot leak handles.
	syscall.ForkLock.Lock()
	var childIn, childOut, childErr syscall.Handle
	dupErr := duplicateInheritable(curProc, syscall.Handle(stdinR.Fd()), &childIn)
	if dupErr == nil {
		dupErr = duplicateInheritable(curProc, syscall.Handle(stdoutW.Fd()), &childOut)
	}
	if dupErr == nil {
		dupErr = duplicateInheritable(curProc, syscall.Handle(stderrW.Fd()), &childErr)
	}

	var pi syscall.ProcessInformation
	var createErr error
	if dupErr == nil {
		var si syscall.StartupInfo
		si.Cb = uint32(unsafe.Sizeof(si))
		si.Flags = syscall.STARTF_USESTDHANDLES
		si.StdInput = childIn
		si.StdOutput = childOut
		si.StdErr = childErr

		flags := uint32(winCreateSuspended | winCreateUnicodeEnvironment)
		createErr = syscall.CreateProcess(
			appNamePtr,
			cmdLinePtr,
			nil,
			nil,
			true,
			flags,
			envPtr,
			dirPtr,
			&si,
			&pi,
		)
	}

	// Close inheritable duplicates in parent immediately before releasing ForkLock.
	if childIn != 0 {
		_ = syscall.CloseHandle(childIn)
	}
	if childOut != 0 {
		_ = syscall.CloseHandle(childOut)
	}
	if childErr != 0 {
		_ = syscall.CloseHandle(childErr)
	}
	syscall.ForkLock.Unlock()

	// Close parent copies of the child pipe ends so stdoutR/stderrR observe EOF when child exits.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	if dupErr != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return ProcessResult{StartErr: fmt.Errorf("duplicate stdio handles: %w", dupErr)}
	}
	if createErr != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return ProcessResult{StartErr: fmt.Errorf("CreateProcess %q: %w", exePath, createErr)}
	}

	defer func() {
		_ = syscall.CloseHandle(pi.Process)
	}()

	// Attach a Windows Job Object while the child is still suspended so timeout kills the entire
	// process tree and we can inspect job-level stats if the command spawns helper child processes.
	jobHandle := attachWindowsJob(pi.Process)
	if jobHandle != 0 {
		defer func() {
			_ = syscall.CloseHandle(jobHandle)
		}()
	}

	// Start child execution and timeout clock together now that CreateProcess & job attachment
	// are complete, so OS/AV spawn latency does not starve spec.Timeout or skew res.Duration.
	if ctx.Err() != nil {
		if jobHandle != 0 {
			_, _, _ = procTerminateJobObject.Call(uintptr(jobHandle), 1)
		} else {
			_ = syscall.TerminateProcess(pi.Process, 1)
		}
		_ = syscall.CloseHandle(pi.Thread)
		closeFiles(stdinW, stdoutR, stderrR)
		return ProcessResult{TimedOut: true}
	}
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	start := time.Now()
	r1, _, resumeErr := procResumeThread.Call(uintptr(pi.Thread))
	_ = syscall.CloseHandle(pi.Thread)
	if r1 == ^uintptr(0) {
		if jobHandle != 0 {
			_, _, _ = procTerminateJobObject.Call(uintptr(jobHandle), 1)
		} else {
			_ = syscall.TerminateProcess(pi.Process, 1)
		}
		closeFiles(stdinW, stdoutR, stderrR)
		return ProcessResult{StartErr: fmt.Errorf("ResumeThread: %w", resumeErr)}
	}

	// Pump stdin concurrently.
	var closeStdinOnce sync.Once
	closeStdin := func() {
		closeStdinOnce.Do(func() { _ = stdinW.Close() })
	}
	stdinErrCh := make(chan error, 1)
	go func() {
		var werr error
		if spec.StdinGen != nil {
			werr = spec.StdinGen(stdinW)
		} else if len(spec.Stdin) > 0 {
			_, werr = stdinW.Write(spec.Stdin)
		}
		closeStdin()
		stdinErrCh <- werr
	}()

	// Drain stdout concurrently.
	var closeStdoutROnce sync.Once
	closeStdoutR := func() {
		closeStdoutROnce.Do(func() { _ = stdoutR.Close() })
	}
	type stdoutResult struct {
		data []byte
		err  error
	}
	stdoutCh := make(chan stdoutResult, 1)
	go func() {
		var stdoutBuf bytes.Buffer
		var rerr error
		if spec.StdoutConsumer != nil {
			rerr = spec.StdoutConsumer(stdoutR)
			// Drain any unread bytes so child cannot block on a full stdout pipe.
			_, _ = io.Copy(io.Discard, stdoutR)
		} else {
			_, rerr = io.Copy(&stdoutBuf, stdoutR)
		}
		closeStdoutR()
		stdoutCh <- stdoutResult{data: stdoutBuf.Bytes(), err: rerr}
	}()

	// Drain stderr concurrently.
	var closeStderrROnce sync.Once
	closeStderrR := func() {
		closeStderrROnce.Do(func() { _ = stderrR.Close() })
	}
	stderrCh := make(chan []byte, 1)
	go func() {
		var stderrBuf bytes.Buffer
		_, _ = io.Copy(&stderrBuf, stderrR)
		closeStderrR()
		stderrCh <- stderrBuf.Bytes()
	}()

	// Aggregate pipe-drain completion so both process exit and pipe EOF share ONE deadline.
	var (
		drainedStdout stdoutResult
		drainedStderr []byte
	)
	pipesDone := make(chan struct{})
	go func() {
		drainedStdout = <-stdoutCh
		drainedStderr = <-stderrCh
		close(pipesDone)
	}()

	// Wait for child exit.
	waitDone := make(chan error, 1)
	go func() {
		_, werr := syscall.WaitForSingleObject(pi.Process, syscall.INFINITE)
		waitDone <- werr
	}()

	var res ProcessResult
	procExited := false
	pipesDrained := false
	pipesClean := false

	for !procExited || !pipesDrained {
		var wCh <-chan error
		if !procExited {
			wCh = waitDone
		}
		var pCh <-chan struct{}
		if !pipesDrained {
			pCh = pipesDone
		}
		select {
		case <-wCh:
			procExited = true
			// Once the primary process exits, close stdin so a stdin writer cannot block if unread.
			closeStdin()
		case <-pCh:
			pipesDrained = true
			pipesClean = true
		case <-ctx.Done():
			res.TimedOut = true
			if jobHandle != 0 {
				_, _, _ = procTerminateJobObject.Call(uintptr(jobHandle), 1)
			}
			_ = syscall.TerminateProcess(pi.Process, 1)
			closeStdin()

			// Bounded teardown wait for kernel to terminate the job tree and close descendant write pipes.
			drainTimer := time.NewTimer(2 * time.Second)
			for !procExited || !pipesDrained {
				var dwCh <-chan error
				if !procExited {
					dwCh = waitDone
				}
				var dpCh <-chan struct{}
				if !pipesDrained {
					dpCh = pipesDone
				}
				select {
				case <-dwCh:
					procExited = true
				case <-dpCh:
					pipesDrained = true
					pipesClean = true
				case <-drainTimer.C:
					// Last-resort pipe close if an escaped descendant outside the Job still holds a handle.
					closeStdoutR()
					closeStderrR()
					procExited = true
					pipesDrained = true
				}
			}
			drainTimer.Stop()
		}
	}
	res.Duration = time.Since(start)

	// Ensure stdin writer cannot hang return.
	closeStdin()
	select {
	case res.StdinWriteErr = <-stdinErrCh:
	case <-time.After(500 * time.Millisecond):
	}

	if pipesClean {
		res.Stdout = drainedStdout.data
		res.StdoutErr = drainedStdout.err
		res.Stderr = drainedStderr
	}

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(pi.Process, &exitCode); err == nil {
		res.ExitCode = int(exitCode)
	} else {
		res.ExitCode = -1
	}

	// Query true Peak RSS BEFORE pi.Process and jobHandle are closed!
	res.PeakRSSBytes = queryWindowsPeakRSS(pi.Process, jobHandle)
	return res
}

func createNonInheritablePipe() (r, w *os.File, err error) {
	var rh, wh syscall.Handle
	// Passing nil SECURITY_ATTRIBUTES ensures neither end is inheritable by default,
	// preventing the child from inheriting stdinW/stdoutR/stderrR and deadlocking on EOF.
	if err := syscall.CreatePipe(&rh, &wh, nil, 0); err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(rh), "|0"), os.NewFile(uintptr(wh), "|1"), nil
}

func duplicateInheritable(curProc, src syscall.Handle, dst *syscall.Handle) error {
	return syscall.DuplicateHandle(curProc, src, curProc, dst, 0, true, syscall.DUPLICATE_SAME_ACCESS)
}

func attachWindowsJob(proc syscall.Handle) syscall.Handle {
	h, _, _ := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return 0
	}
	var info winJobObjectExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = winJobObjectLimitKillClose
	r1, _, _ := procSetInfoJobObject.Call(
		h,
		uintptr(winJobExtendedLimitInfo),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0
	}
	r2, _, _ := procAssignProcessToJob.Call(h, uintptr(proc))
	if r2 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0
	}
	return syscall.Handle(h)
}

func queryWindowsPeakRSS(proc syscall.Handle, job syscall.Handle) uint64 {
	var peak uint64

	var pmc winProcessMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	ok := false
	if procK32GetProcessMemoryInfo.Find() == nil {
		r1, _, _ := procK32GetProcessMemoryInfo.Call(uintptr(proc), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
		ok = r1 != 0
	}
	if !ok && procPsapiGetProcessMemInfo.Find() == nil {
		r1, _, _ := procPsapiGetProcessMemInfo.Call(uintptr(proc), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
		ok = r1 != 0
	}
	if ok {
		peak = uint64(pmc.PeakWorkingSetSize)
	}

	if job != 0 {
		var acct winJobObjectBasicAccountingInfo
		rAcct, _, _ := procQueryInfoJobObject.Call(
			uintptr(job),
			uintptr(winJobBasicAccountingInfo),
			uintptr(unsafe.Pointer(&acct)),
			unsafe.Sizeof(acct),
			0,
		)
		var ext winJobObjectExtendedLimitInfo
		rExt, _, _ := procQueryInfoJobObject.Call(
			uintptr(job),
			uintptr(winJobExtendedLimitInfo),
			uintptr(unsafe.Pointer(&ext)),
			unsafe.Sizeof(ext),
			0,
		)
		if rExt != 0 {
			jobPeak := uint64(ext.PeakJobMemoryUsed)
			if jobPeak == 0 {
				jobPeak = uint64(ext.PeakProcessMemoryUsed)
			}
			// For direct single-process binaries, PeakWorkingSetSize is exact physical RSS.
			// Fall back to jobPeak if PeakWorkingSetSize failed or if a wrapper launched child processes.
			if peak == 0 || (rAcct != 0 && acct.TotalProcesses > 1 && jobPeak > peak) {
				peak = jobPeak
			}
		}
	}

	return peak
}

func makeWindowsCmdLine(argv []string) string {
	var b strings.Builder
	for i, arg := range argv {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(syscall.EscapeArg(arg))
	}
	return b.String()
}

func createUTF16EnvBlock(env []string) []uint16 {
	if len(env) == 0 {
		return []uint16{0, 0}
	}
	var block []uint16
	for _, s := range env {
		// Skip malformed entries containing NUL bytes.
		u, err := syscall.UTF16FromString(s)
		if err != nil {
			continue
		}
		block = append(block, u...)
	}
	block = append(block, 0)
	return block
}

func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

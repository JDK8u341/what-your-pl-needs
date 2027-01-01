//go:build windows

package harness

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const (
	winExtendedStartupInfoPresent  = 0x00080000
	winProcThreadAttrPseudoConsole = 0x00020016
)

var (
	procCreatePseudoConsole           = modKernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole           = modKernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole            = modKernel32.NewProc("ClosePseudoConsole")
	procInitProcThreadAttributeList   = modKernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttribute     = modKernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttributeList = modKernel32.NewProc("DeleteProcThreadAttributeList")
	procCreateProcessW                = modKernel32.NewProc("CreateProcessW")
	procGetConsoleMode                = modKernel32.NewProc("GetConsoleMode")
	procSetConsoleMode                = modKernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo    = modKernel32.NewProc("GetConsoleScreenBufferInfo")
)

type winStartupInfoEx struct {
	StartupInfo   syscall.StartupInfo
	AttributeList uintptr
}

func packWinCoord(cols, rows int) uintptr {
	x := uint32(uint16(int16(cols)))
	y := uint32(uint16(int16(rows)))
	return uintptr(x | (y << 16))
}

type winPTYBackend struct {
	mu        sync.Mutex
	hPC       syscall.Handle
	proc      syscall.Handle
	job       syscall.Handle
	ptyInR    *os.File
	ptyInW    *os.File
	ptyOutR   *os.File
	ptyOutW   *os.File
	inWOnce   sync.Once
	closeOnce sync.Once
	killed    bool
}

func startPTYPlatform(_ context.Context, spec suites.PTYRunSpec, cols, rows int) (ptyBackend, error) {
	if procCreatePseudoConsole.Find() != nil {
		return nil, fmt.Errorf("CreatePseudoConsole not available on this Windows version")
	}

	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return nil, err
	}
	argv := make([]string, len(spec.Argv))
	copy(argv, spec.Argv)
	argv[0] = exePath
	if ext := strings.ToLower(filepath.Ext(exePath)); ext == ".bat" || ext == ".cmd" {
		comspec := os.Getenv("COMSPEC")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		resolvedCmd, err := resolveExecutable(comspec, "")
		if err != nil {
			return nil, err
		}
		exePath = resolvedCmd
		argv = append([]string{exePath, "/c"}, argv...)
	}

	ptyInR, ptyInW, err := createNonInheritablePipe()
	if err != nil {
		return nil, fmt.Errorf("create ConPTY input pipe: %w", err)
	}
	ptyOutR, ptyOutW, err := createNonInheritablePipe()
	if err != nil {
		closeFiles(ptyInR, ptyInW)
		return nil, fmt.Errorf("create ConPTY output pipe: %w", err)
	}

	var hPC syscall.Handle
	hr, _, callErr := procCreatePseudoConsole.Call(
		packWinCoord(cols, rows),
		ptyInR.Fd(),
		ptyOutW.Fd(),
		0,
		uintptr(unsafe.Pointer(&hPC)),
	)
	if hr != 0 {
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("CreatePseudoConsole failed: HRESULT=0x%x (%v)", uint32(hr), callErr)
	}

	var attrListSize uintptr
	_, _, _ = procInitProcThreadAttributeList.Call(0, 1, 0, uintptr(unsafe.Pointer(&attrListSize)))
	if attrListSize == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("InitializeProcThreadAttributeList returned size 0")
	}
	attrWords := make([]uint64, (attrListSize+7)/8)
	attrPtr := uintptr(unsafe.Pointer(&attrWords[0]))
	r1, _, errInit := procInitProcThreadAttributeList.Call(attrPtr, 1, 0, uintptr(unsafe.Pointer(&attrListSize)))
	if r1 == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("InitializeProcThreadAttributeList: %w", errInit)
	}
	cleanupAttrList := func() {
		_, _, _ = procDeleteProcThreadAttributeList.Call(attrPtr)
	}

	r2, _, errUpd := procUpdateProcThreadAttribute.Call(
		attrPtr,
		0,
		winProcThreadAttrPseudoConsole,
		uintptr(hPC),
		unsafe.Sizeof(hPC),
		0,
		0,
	)
	if r2 == 0 {
		cleanupAttrList()
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("UpdateProcThreadAttribute(PSEUDOCONSOLE): %w", errUpd)
	}

	appNamePtr, err := syscall.UTF16PtrFromString(exePath)
	if err != nil {
		cleanupAttrList()
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, err
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(makeWindowsCmdLine(argv))
	if err != nil {
		cleanupAttrList()
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, err
	}
	var dirPtr *uint16
	if spec.WorkDir != "" {
		dirPtr, err = syscall.UTF16PtrFromString(spec.WorkDir)
		if err != nil {
			cleanupAttrList()
			_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
			closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
			return nil, err
		}
	}
	envUTF16 := createUTF16EnvBlock(buildEnvList(spec.Env, spec.UnsetEnv))
	var envPtr *uint16
	if len(envUTF16) > 0 {
		envPtr = &envUTF16[0]
	}

	var siEx winStartupInfoEx
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	// Clear inherited parent stdio pipes (e.g. when runner is invoked under `go test` or redirected pipes)
	// so the child attaches its stdio directly to the ConPTY console rather than parent pipes.
	siEx.StartupInfo.Flags = syscall.STARTF_USESTDHANDLES
	siEx.AttributeList = attrPtr
	var pi syscall.ProcessInformation

	flags := uint32(winCreateSuspended | winCreateUnicodeEnvironment | winExtendedStartupInfoPresent)
	syscall.ForkLock.Lock()
	r3, _, createErr := procCreateProcessW.Call(
		uintptr(unsafe.Pointer(appNamePtr)),
		uintptr(unsafe.Pointer(cmdLinePtr)),
		0,
		0,
		0,
		uintptr(flags),
		uintptr(unsafe.Pointer(envPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(unsafe.Pointer(&siEx)),
		uintptr(unsafe.Pointer(&pi)),
	)
	syscall.ForkLock.Unlock()
	cleanupAttrList()

	if r3 == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("CreateProcessW(ConPTY %q): %w", exePath, createErr)
	}

	job := attachWindowsJob(pi.Process)
	resumed, _, resumeErr := procResumeThread.Call(uintptr(pi.Thread))
	_ = syscall.CloseHandle(pi.Thread)
	if resumed == ^uintptr(0) {
		if job != 0 {
			_, _, _ = procTerminateJobObject.Call(uintptr(job), 1)
			_ = syscall.CloseHandle(job)
		} else {
			_ = syscall.TerminateProcess(pi.Process, 1)
		}
		_ = syscall.CloseHandle(pi.Process)
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		closeFiles(ptyInR, ptyInW, ptyOutR, ptyOutW)
		return nil, fmt.Errorf("ResumeThread: %w", resumeErr)
	}

	return &winPTYBackend{
		hPC:     hPC,
		proc:    pi.Process,
		job:     job,
		ptyInR:  ptyInR,
		ptyInW:  ptyInW,
		ptyOutR: ptyOutR,
		ptyOutW: ptyOutW,
	}, nil
}

func (b *winPTYBackend) Read(p []byte) (int, error)  { return b.ptyOutR.Read(p) }
func (b *winPTYBackend) Write(p []byte) (int, error) { return b.ptyInW.Write(p) }

func (b *winPTYBackend) Resize(cols, rows int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hPC == 0 {
		return fmt.Errorf("ResizePseudoConsole: pseudo console closed")
	}
	hr, _, err := procResizePseudoConsole.Call(uintptr(b.hPC), packWinCoord(cols, rows))
	if hr != 0 {
		return fmt.Errorf("ResizePseudoConsole failed: HRESULT=0x%x (%v)", uint32(hr), err)
	}
	return nil
}

func (b *winPTYBackend) SignalTerm() error {
	b.inWOnce.Do(func() {
		if b.ptyInW != nil {
			_ = b.ptyInW.Close()
		}
	})
	return nil
}

func (b *winPTYBackend) Kill() error {
	_ = b.SignalTerm()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.killed {
		return nil
	}
	b.killed = true
	if b.job != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(b.job), 1)
	}
	if b.proc != 0 {
		_ = syscall.TerminateProcess(b.proc, 1)
	}
	return nil
}

func (b *winPTYBackend) WaitProcess() (int, uint64, error) {
	b.mu.Lock()
	proc := b.proc
	b.mu.Unlock()
	if proc == 0 {
		return -1, 0, nil
	}

	_, werr := syscall.WaitForSingleObject(proc, syscall.INFINITE)

	b.mu.Lock()
	var code uint32
	exitCode := -1
	if b.proc != 0 {
		if err := syscall.GetExitCodeProcess(b.proc, &code); err == nil {
			exitCode = int(code)
		}
	}
	var peak uint64
	if b.proc != 0 {
		peak = queryWindowsPeakRSS(b.proc, b.job)
	}

	b.closeOnce.Do(func() {
		if b.proc != 0 {
			_ = syscall.CloseHandle(b.proc)
			b.proc = 0
		}
		if b.job != 0 {
			_ = syscall.CloseHandle(b.job)
			b.job = 0
		}
		// ConPTY Drain Invariant: ClosePseudoConsole flushes remaining output into ptyOutW
		// while drainLoop is actively reading ptyOutR; only close ptyOutW AFTER ClosePseudoConsole.
		if b.hPC != 0 {
			_, _, _ = procClosePseudoConsole.Call(uintptr(b.hPC))
			b.hPC = 0
		}
		_ = b.ptyOutW.Close()
		_ = b.ptyInR.Close()
		_ = b.SignalTerm()
	})
	b.mu.Unlock()
	return exitCode, peak, werr
}

func (b *winPTYBackend) ClosePipeReaders() {
	if b.ptyOutR != nil {
		_ = b.ptyOutR.Close()
	}
}

// --- ManagedProcess Windows backend (used by net_protocol.go) ---

type winManagedBackend struct {
	mu        sync.Mutex
	proc      syscall.Handle
	job       syscall.Handle
	stdinW    *safeWriteCloser
	stdoutR   *os.File
	stderrR   *os.File
	killed    bool
	closeOnce sync.Once
}

func startManagedPlatform(_ context.Context, spec suites.ManagedProcSpec) (managedProcBackend, error) {
	if len(spec.Argv) == 0 {
		return nil, fmt.Errorf("empty argv")
	}
	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return nil, err
	}
	argv := make([]string, len(spec.Argv))
	copy(argv, spec.Argv)
	argv[0] = exePath

	if ext := strings.ToLower(filepath.Ext(exePath)); ext == ".bat" || ext == ".cmd" {
		comspec := os.Getenv("COMSPEC")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		resolvedCmd, err := resolveExecutable(comspec, "")
		if err != nil {
			return nil, err
		}
		exePath = resolvedCmd
		argv = append([]string{exePath, "/c"}, argv...)
	}

	stdinR, stdinW, err := createNonInheritablePipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := createNonInheritablePipe()
	if err != nil {
		closeFiles(stdinR, stdinW)
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrR, stderrW, err := createNonInheritablePipe()
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW)
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	curProc, err := syscall.GetCurrentProcess()
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return nil, err
	}

	appNamePtr, err := syscall.UTF16PtrFromString(exePath)
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return nil, err
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(makeWindowsCmdLine(argv))
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return nil, err
	}
	var dirPtr *uint16
	if spec.WorkDir != "" {
		dirPtr, err = syscall.UTF16PtrFromString(spec.WorkDir)
		if err != nil {
			closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
			return nil, err
		}
	}
	envUTF16 := createUTF16EnvBlock(buildEnvList(spec.Env, spec.UnsetEnv))
	var envPtr *uint16
	if len(envUTF16) > 0 {
		envPtr = &envUTF16[0]
	}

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

	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	if dupErr != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return nil, fmt.Errorf("duplicate stdio handles: %w", dupErr)
	}
	if createErr != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return nil, fmt.Errorf("CreateProcess %q: %w", exePath, createErr)
	}

	job := attachWindowsJob(pi.Process)
	resumed, _, resumeErr := procResumeThread.Call(uintptr(pi.Thread))
	_ = syscall.CloseHandle(pi.Thread)
	if resumed == ^uintptr(0) {
		if job != 0 {
			_, _, _ = procTerminateJobObject.Call(uintptr(job), 1)
			_ = syscall.CloseHandle(job)
		} else {
			_ = syscall.TerminateProcess(pi.Process, 1)
		}
		_ = syscall.CloseHandle(pi.Process)
		closeFiles(stdinW, stdoutR, stderrR)
		return nil, fmt.Errorf("ResumeThread: %w", resumeErr)
	}

	return &winManagedBackend{
		proc:    pi.Process,
		job:     job,
		stdinW:  &safeWriteCloser{f: stdinW},
		stdoutR: stdoutR,
		stderrR: stderrR,
	}, nil
}

func (b *winManagedBackend) StdoutReader() io.ReadCloser { return b.stdoutR }
func (b *winManagedBackend) StderrReader() io.ReadCloser { return b.stderrR }
func (b *winManagedBackend) StdinWriter() io.WriteCloser { return b.stdinW }

func (b *winManagedBackend) SignalTerm() error {
	return b.stdinW.Close()
}

func (b *winManagedBackend) Kill() error {
	defer b.stdinW.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.killed {
		return nil
	}
	b.killed = true
	if b.job != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(b.job), 1)
	}
	if b.proc != 0 {
		_ = syscall.TerminateProcess(b.proc, 1)
	}
	return nil
}

func (b *winManagedBackend) WaitExit() (int, uint64, error) {
	b.mu.Lock()
	proc := b.proc
	b.mu.Unlock()
	if proc == 0 {
		return -1, 0, nil
	}

	_, werr := syscall.WaitForSingleObject(proc, syscall.INFINITE)

	b.mu.Lock()
	var code uint32
	exitCode := -1
	if b.proc != 0 {
		if err := syscall.GetExitCodeProcess(b.proc, &code); err == nil {
			exitCode = int(code)
		}
	}
	var peak uint64
	if b.proc != 0 {
		peak = queryWindowsPeakRSS(b.proc, b.job)
	}

	b.closeOnce.Do(func() {
		_ = b.stdinW.Close()
		if b.proc != 0 {
			_ = syscall.CloseHandle(b.proc)
			b.proc = 0
		}
		if b.job != 0 {
			_ = syscall.CloseHandle(b.job)
			b.job = 0
		}
	})
	b.mu.Unlock()
	return exitCode, peak, werr
}

type winSmallRect struct {
	Left, Top, Right, Bottom int16
}

type winCoord struct {
	X, Y int16
}

type winConsoleScreenBufferInfo struct {
	Size              winCoord
	CursorPosition    winCoord
	Attributes        uint16
	Window            winSmallRect
	MaximumWindowSize winCoord
}

func enableRawTerminalForTest() func() {
	const (
		enableProcessedInput     = 0x0001
		enableLineInput          = 0x0002
		enableEchoInput          = 0x0004
		enableWindowInput        = 0x0008
		enableVirtualTerminalIn  = 0x0020
		enableProcessedOutput    = 0x0001
		enableVirtualTerminalOut = 0x0004
	)
	hIn, errIn := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	var oldIn uint32
	var haveIn bool
	if errIn == nil && hIn != 0 && hIn != syscall.InvalidHandle {
		r1, _, _ := procGetConsoleMode.Call(uintptr(hIn), uintptr(unsafe.Pointer(&oldIn)))
		if r1 != 0 {
			haveIn = true
			newIn := (oldIn &^ (enableProcessedInput | enableLineInput | enableEchoInput)) | enableWindowInput | enableVirtualTerminalIn
			_, _, _ = procSetConsoleMode.Call(uintptr(hIn), uintptr(newIn))
		}
	}
	hOut, errOut := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	var oldOut uint32
	var haveOut bool
	if errOut == nil && hOut != 0 && hOut != syscall.InvalidHandle {
		r1, _, _ := procGetConsoleMode.Call(uintptr(hOut), uintptr(unsafe.Pointer(&oldOut)))
		if r1 != 0 {
			haveOut = true
			newOut := oldOut | enableProcessedOutput | enableVirtualTerminalOut
			_, _, _ = procSetConsoleMode.Call(uintptr(hOut), uintptr(newOut))
		}
	}
	return func() {
		if haveIn {
			_, _, _ = procSetConsoleMode.Call(uintptr(hIn), uintptr(oldIn))
		}
		if haveOut {
			_, _, _ = procSetConsoleMode.Call(uintptr(hOut), uintptr(oldOut))
		}
	}
}

func getTerminalSizeForTest() (cols, rows int) {
	hOut, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	if err != nil || hOut == 0 || hOut == syscall.InvalidHandle {
		return 0, 0
	}
	var info winConsoleScreenBufferInfo
	r1, _, _ := procGetConsoleScreenBufferInfo.Call(uintptr(hOut), uintptr(unsafe.Pointer(&info)))
	if r1 == 0 {
		return 0, 0
	}
	return int(info.Window.Right - info.Window.Left + 1), int(info.Window.Bottom - info.Window.Top + 1)
}

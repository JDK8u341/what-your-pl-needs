//go:build !windows

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

type unixWinsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func setUnixWinSize(fd uintptr, cols, rows int) error {
	ws := unixWinsize{
		Row: uint16(rows),
		Col: uint16(cols),
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ptyTIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return errno
	}
	return nil
}

type unixPTYBackend struct {
	master    *os.File
	cmd       *exec.Cmd
	pid       int
	killOnce  sync.Once
	closeOnce sync.Once
}

func startPTYPlatform(spec suites.PTYRunSpec, cols, rows int) (ptyBackend, error) {
	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return nil, err
	}

	master, slave, err := openOSPTY()
	if err != nil {
		return nil, err
	}
	if err := setUnixWinSize(master.Fd(), cols, rows); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, fmt.Errorf("set initial winsize: %w", err)
	}

	cmd := exec.Command(exePath, spec.Argv[1:]...)
	cmd.Dir = spec.WorkDir
	cmd.Env = buildEnvList(spec.Env, spec.UnsetEnv)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := cmd.Start(); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, fmt.Errorf("start PTY process %q: %w", exePath, err)
	}
	_ = slave.Close()

	return &unixPTYBackend{
		master: master,
		cmd:    cmd,
		pid:    cmd.Process.Pid,
	}, nil
}

func (b *unixPTYBackend) Read(p []byte) (int, error) {
	n, err := b.master.Read(p)
	if err != nil && errors.Is(err, syscall.EIO) {
		return n, io.EOF
	}
	return n, err
}

func (b *unixPTYBackend) Write(p []byte) (int, error) {
	return b.master.Write(p)
}

func (b *unixPTYBackend) Resize(cols, rows int) error {
	if err := setUnixWinSize(b.master.Fd(), cols, rows); err != nil {
		return err
	}
	if b.pid > 0 {
		_ = syscall.Kill(-b.pid, syscall.SIGWINCH)
	}
	return nil
}

func (b *unixPTYBackend) SignalTerm() error {
	if b.pid > 0 {
		_ = syscall.Kill(-b.pid, syscall.SIGTERM)
		_ = b.cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}

func (b *unixPTYBackend) Kill() error {
	b.killOnce.Do(func() {
		if b.pid > 0 {
			_ = syscall.Kill(-b.pid, syscall.SIGKILL)
		}
		if b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
		}
	})
	return nil
}

func (b *unixPTYBackend) WaitProcess() (int, uint64, error) {
	werr := b.cmd.Wait()
	exitCode := 0
	if werr != nil {
		var exitErr *exec.ExitError
		if errors.As(werr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	var peak uint64
	if b.cmd.ProcessState != nil {
		if ru, ok := b.cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && ru != nil && ru.Maxrss > 0 {
			if runtime.GOOS == "darwin" {
				peak = uint64(ru.Maxrss)
			} else {
				peak = uint64(ru.Maxrss) * 1024
			}
		}
	}
	return exitCode, peak, werr
}

func (b *unixPTYBackend) ClosePipeReaders() {
	b.closeOnce.Do(func() {
		if b.master != nil {
			_ = b.master.Close()
		}
	})
}

// --- ManagedProcess Unix backend (used by net_protocol.go) ---

type unixManagedBackend struct {
	cmd      *exec.Cmd
	pid      int
	stdinW   *safeWriteCloser
	stdoutR  *os.File
	stderrR  *os.File
	killOnce sync.Once
}

func startManagedPlatform(_ context.Context, spec suites.ManagedProcSpec) (managedProcBackend, error) {
	if len(spec.Argv) == 0 {
		return nil, fmt.Errorf("empty argv")
	}
	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return nil, err
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	cmd := exec.Command(exePath, spec.Argv[1:]...)
	cmd.Dir = spec.WorkDir
	cmd.Env = buildEnvList(spec.Env, spec.UnsetEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, fmt.Errorf("start %q: %w", exePath, err)
	}

	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	return &unixManagedBackend{
		cmd:     cmd,
		pid:     cmd.Process.Pid,
		stdinW:  &safeWriteCloser{f: stdinW},
		stdoutR: stdoutR,
		stderrR: stderrR,
	}, nil
}

func (b *unixManagedBackend) StdoutReader() io.ReadCloser { return b.stdoutR }
func (b *unixManagedBackend) StderrReader() io.ReadCloser { return b.stderrR }
func (b *unixManagedBackend) StdinWriter() io.WriteCloser { return b.stdinW }

func (b *unixManagedBackend) SignalTerm() error {
	_ = b.stdinW.Close()
	if b.pid > 0 {
		_ = syscall.Kill(-b.pid, syscall.SIGTERM)
	}
	if b.cmd.Process != nil {
		_ = b.cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}

func (b *unixManagedBackend) Kill() error {
	defer b.stdinW.Close()
	b.killOnce.Do(func() {
		if b.pid > 0 {
			_ = syscall.Kill(-b.pid, syscall.SIGKILL)
		}
		if b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
		}
	})
	return nil
}

func (b *unixManagedBackend) WaitExit() (int, uint64, error) {
	werr := b.cmd.Wait()
	_ = b.stdinW.Close()
	exitCode := 0
	if werr != nil {
		var exitErr *exec.ExitError
		if errors.As(werr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	var peak uint64
	if b.cmd.ProcessState != nil {
		if ru, ok := b.cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && ru != nil && ru.Maxrss > 0 {
			if runtime.GOOS == "darwin" {
				peak = uint64(ru.Maxrss)
			} else {
				peak = uint64(ru.Maxrss) * 1024
			}
		}
	}
	return exitCode, peak, werr
}

func enableRawTerminalForTest() func() {
	cmd := exec.Command("stty", "raw", "-echo")
	cmd.Stdin = os.Stdin
	_ = cmd.Run()
	return func() {
		rst := exec.Command("stty", "sane")
		rst.Stdin = os.Stdin
		_ = rst.Run()
	}
}

func getTerminalSizeForTest() (cols, rows int) {
	var ws unixWinsize
	// TIOCGWINSZ: 0x5413 on Linux, 0x40087468 on macOS.
	req := uintptr(0x5413)
	if runtime.GOOS == "darwin" {
		req = 0x40087468
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), req, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return 0, 0
	}
	return int(ws.Col), int(ws.Row)
}

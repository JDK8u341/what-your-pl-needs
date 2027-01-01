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
	child     *unixChild
	pid       int
	killOnce  sync.Once
	closeOnce sync.Once
}

func startPTYPlatform(ctx context.Context, spec suites.PTYRunSpec, cols, rows int) (ptyBackend, error) {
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

	child, err := startUnixChild(ctx, exePath, spec.Argv[1:], spec.WorkDir, buildEnvList(spec.Env, spec.UnsetEnv), []*os.File{slave, slave, slave}, true)
	_ = slave.Close()
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("start PTY process %q: %w", exePath, err)
	}
	return &unixPTYBackend{master: master, child: child, pid: child.process.Pid}, nil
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
	b.child.signalTerm()
	return nil
}

func (b *unixPTYBackend) Kill() error {
	b.killOnce.Do(b.child.kill)
	return nil
}

func (b *unixPTYBackend) WaitProcess() (int, uint64, error) {
	return b.child.wait()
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
	child    *unixChild
	pid      int
	stdinW   *safeWriteCloser
	stdoutR  *os.File
	stderrR  *os.File
	killOnce sync.Once
}

func startManagedPlatform(ctx context.Context, spec suites.ManagedProcSpec) (managedProcBackend, error) {
	if len(spec.Argv) == 0 {
		return nil, fmt.Errorf("empty argv")
	}
	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return nil, err
	}

	child, stdinW, stdoutR, stderrR, err := startUnixPiped(ctx, exePath, spec.Argv[1:], spec.WorkDir, buildEnvList(spec.Env, spec.UnsetEnv))
	if err != nil {
		return nil, fmt.Errorf("start %q: %w", exePath, err)
	}
	return &unixManagedBackend{child: child, pid: child.process.Pid, stdinW: &safeWriteCloser{f: stdinW}, stdoutR: stdoutR, stderrR: stderrR}, nil
}

func (b *unixManagedBackend) StdoutReader() io.ReadCloser { return b.stdoutR }
func (b *unixManagedBackend) StderrReader() io.ReadCloser { return b.stderrR }
func (b *unixManagedBackend) StdinWriter() io.WriteCloser { return b.stdinW }

func (b *unixManagedBackend) SignalTerm() error {
	_ = b.stdinW.Close()
	b.child.signalTerm()
	return nil
}

func (b *unixManagedBackend) Kill() error {
	defer b.stdinW.Close()
	b.killOnce.Do(b.child.kill)
	return nil
}

func (b *unixManagedBackend) WaitExit() (int, uint64, error) {
	code, peak, err := b.child.wait()
	_ = b.stdinW.Close()
	return code, peak, err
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

func (b *unixPTYBackend) PreExecRSSBound() uint64     { return b.child.preExecBound }
func (b *unixManagedBackend) PreExecRSSBound() uint64 { return b.child.preExecBound }

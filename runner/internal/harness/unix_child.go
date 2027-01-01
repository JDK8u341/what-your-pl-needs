//go:build !windows

package harness

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// unixChild is always the actual SUT process, not a measuring parent.
type unixChild struct {
	process *os.Process
	// Any pre-exec contribution to wait4's peak is <= preExecBound.
	preExecBound uint64
}

func (p *unixChild) wait() (int, uint64, error) {
	state, err := p.process.Wait()
	if err != nil {
		return -1, 0, err
	}
	var peak uint64
	if ru, ok := state.SysUsage().(*syscall.Rusage); ok && ru != nil && ru.Maxrss > 0 {
		peak = uint64(ru.Maxrss)
		if runtime.GOOS != "darwin" {
			peak *= 1024
		}
	}
	if !state.Success() {
		err = &exec.ExitError{ProcessState: state}
	}
	return state.ExitCode(), peak, err
}

func (p *unixChild) kill() {
	_ = syscall.Kill(-p.process.Pid, syscall.SIGKILL)
	_ = p.process.Kill()
}

func (p *unixChild) signalTerm() {
	_ = syscall.Kill(-p.process.Pid, syscall.SIGTERM)
	_ = p.process.Signal(syscall.SIGTERM)
}

func startUnixPiped(ctx context.Context, exe string, args []string, dir string, env []string) (p *unixChild, stdinW, stdoutR, stderrR *os.File, err error) {
	var owned []*os.File
	defer func() {
		if err != nil {
			for _, f := range owned {
				_ = f.Close()
			}
		}
	}()
	pair := func() (*os.File, *os.File, error) {
		r, w, e := os.Pipe()
		if e == nil {
			owned = append(owned, r, w)
		}
		return r, w, e
	}
	var stdinR, stdoutW, stderrW *os.File
	stdinR, stdinW, err = pair()
	if err != nil {
		return
	}
	stdoutR, stdoutW, err = pair()
	if err != nil {
		return
	}
	stderrR, stderrW, err = pair()
	if err != nil {
		return
	}
	p, err = startUnixChild(ctx, exe, args, dir, env, []*os.File{stdinR, stdoutW, stderrW}, false)
	if err != nil {
		return
	}
	for _, f := range []io.Closer{stdinR, stdoutW, stderrW} {
		_ = f.Close()
	}
	return
}

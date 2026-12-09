//go:build !windows

package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// RunProcess executes a child process on Unix (Linux/macOS) in its own process group so
// timeouts terminate the entire descendant tree, and collects exact Peak RSS from rusage.Maxrss.
func RunProcess(ctx context.Context, spec ProcessSpec) ProcessResult {
	if len(spec.Argv) == 0 {
		return ProcessResult{StartErr: fmt.Errorf("empty argv")}
	}

	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return ProcessResult{StartErr: err}
	}

	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}

	cmd := exec.Command(exePath, spec.Argv[1:]...)
	cmd.Dir = spec.WorkDir
	cmd.Env = buildEnvList(spec.Env, spec.UnsetEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return ProcessResult{StartErr: fmt.Errorf("stdin pipe: %w", err)}
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return ProcessResult{StartErr: fmt.Errorf("stdout pipe: %w", err)}
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return ProcessResult{StartErr: fmt.Errorf("stderr pipe: %w", err)}
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return ProcessResult{StartErr: fmt.Errorf("start %q: %w", exePath, err)}
	}

	var closeStdinOnce sync.Once
	closeStdin := func() {
		closeStdinOnce.Do(func() { _ = stdinPipe.Close() })
	}
	stdinErrCh := make(chan error, 1)
	go func() {
		var werr error
		if spec.StdinGen != nil {
			werr = spec.StdinGen(stdinPipe)
		} else if len(spec.Stdin) > 0 {
			_, werr = stdinPipe.Write(spec.Stdin)
		}
		closeStdin()
		stdinErrCh <- werr
	}()

	var stdoutBuf bytes.Buffer
	stdoutErrCh := make(chan error, 1)
	go func() {
		var rerr error
		if spec.StdoutConsumer != nil {
			rerr = spec.StdoutConsumer(stdoutPipe)
			_, _ = io.Copy(io.Discard, stdoutPipe)
		} else {
			_, rerr = io.Copy(&stdoutBuf, stdoutPipe)
		}
		stdoutErrCh <- rerr
	}()

	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&stderrBuf, stderrPipe)
		close(stderrDone)
	}()

	waitCh := make(chan error, 1)
	go func() {
		// Drain pipes before Wait as required by os/exec.Cmd.StdoutPipe contract.
		stdoutErr := <-stdoutErrCh
		<-stderrDone
		closeStdin()
		stdinErr := <-stdinErrCh
		werr := cmd.Wait()
		if werr == nil && stdoutErr != nil {
			waitCh <- stdoutErrWrapper{err: stdoutErr, stdinErr: stdinErr}
			return
		}
		waitCh <- waitOutcome{waitErr: werr, stdoutErr: stdoutErr, stdinErr: stdinErr}
	}()

	var res ProcessResult
	var waitErr error
	select {
	case raw := <-waitCh:
		res.Duration = time.Since(start)
		switch v := raw.(type) {
		case stdoutErrWrapper:
			res.StdoutErr = v.err
			res.StdinWriteErr = v.stdinErr
		case waitOutcome:
			waitErr = v.waitErr
			res.StdoutErr = v.stdoutErr
			res.StdinWriteErr = v.stdinErr
		}
	case <-ctx.Done():
		res.TimedOut = true
		res.Duration = time.Since(start)
		if cmd.Process != nil {
			// Kill the entire process group.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
		}
		select {
		case raw := <-waitCh:
			if v, ok := raw.(waitOutcome); ok {
				waitErr = v.waitErr
				res.StdoutErr = v.stdoutErr
				res.StdinWriteErr = v.stdinErr
			}
		case <-time.After(2 * time.Second):
		}
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}

	if cmd.ProcessState != nil {
		if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && ru != nil && ru.Maxrss > 0 {
			if runtime.GOOS == "darwin" {
				res.PeakRSSBytes = uint64(ru.Maxrss)
			} else {
				// Linux and BSDs report ru_maxrss in kilobytes.
				res.PeakRSSBytes = uint64(ru.Maxrss) * 1024
			}
		}
	}

	res.Stdout = stdoutBuf.Bytes()
	res.Stderr = stderrBuf.Bytes()
	return res
}

type stdoutErrWrapper struct {
	err      error
	stdinErr error
}

func (s stdoutErrWrapper) Error() string { return s.err.Error() }

type waitOutcome struct {
	waitErr   error
	stdoutErr error
	stdinErr  error
}

func (w waitOutcome) Error() string {
	if w.waitErr != nil {
		return w.waitErr.Error()
	}
	return ""
}

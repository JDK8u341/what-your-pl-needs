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
// timeouts terminate the entire descendant tree, and collects kernel-reported Peak RSS from rusage.Maxrss. On Linux this may
// include pre-exec memory; see docs/LINUX_RSS.md.
func RunProcess(ctx context.Context, spec ProcessSpec) ProcessResult {
	if len(spec.Argv) == 0 {
		return ProcessResult{StartErr: fmt.Errorf("empty argv")}
	}

	exePath, err := resolveExecutable(spec.Argv[0], spec.CommandBaseDir)
	if err != nil {
		return ProcessResult{StartErr: err}
	}

	if ctx.Err() != nil {
		return ProcessResult{TimedOut: true}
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

	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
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

	type stdoutResult struct {
		data []byte
		err  error
	}
	stdoutCh := make(chan stdoutResult, 1)
	go func() {
		var stdoutBuf bytes.Buffer
		var rerr error
		if spec.StdoutConsumer != nil {
			rerr = spec.StdoutConsumer(stdoutPipe)
			_, _ = io.Copy(io.Discard, stdoutPipe)
		} else {
			_, rerr = io.Copy(&stdoutBuf, stdoutPipe)
		}
		stdoutCh <- stdoutResult{data: stdoutBuf.Bytes(), err: rerr}
	}()

	stderrCh := make(chan []byte, 1)
	go func() {
		var stderrBuf bytes.Buffer
		_, _ = io.Copy(&stderrBuf, stderrPipe)
		stderrCh <- stderrBuf.Bytes()
	}()

	waitCh := make(chan waitOutcome, 1)
	go func() {
		// Drain pipes before Wait as required by os/exec.Cmd.StdoutPipe contract.
		so := <-stdoutCh
		se := <-stderrCh
		// EOF on both output streams does not imply the child has finished
		// reading stdin. Wait reaps the process and closes its remaining pipes.
		werr := cmd.Wait()
		stdinErr := <-stdinErrCh
		var peak uint64
		if cmd.ProcessState != nil {
			if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && ru.Maxrss > 0 {
				peak = uint64(ru.Maxrss)
				if runtime.GOOS != "darwin" {
					peak *= 1024 // Linux/BSD report KiB; Darwin reports bytes.
				}
			}
		}
		waitCh <- waitOutcome{
			peakRSS:   peak,
			waitErr:   werr,
			stdout:    so.data,
			stdoutErr: so.err,
			stderr:    se,
			stdinErr:  stdinErr,
		}
	}()

	var res ProcessResult
	var waitErr error
	select {
	case out := <-waitCh:
		res.Duration = time.Since(start)
		res.PeakRSSBytes = out.peakRSS
		waitErr = out.waitErr
		res.Stdout = out.stdout
		res.StdoutErr = out.stdoutErr
		res.Stderr = out.stderr
		res.StdinWriteErr = out.stdinErr
	case <-ctx.Done():
		res.TimedOut = true
		if cmd.Process != nil {
			// Kill the entire process group.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
		}
		closeStdin()
		select {
		case out := <-waitCh:
			res.PeakRSSBytes = out.peakRSS
			waitErr = out.waitErr
			res.Stdout = out.stdout
			res.StdoutErr = out.stdoutErr
			res.Stderr = out.stderr
			res.StdinWriteErr = out.stdinErr
		case <-time.After(2 * time.Second):
		}
		res.Duration = time.Since(start)
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}

	return res
}

type waitOutcome struct {
	peakRSS   uint64
	waitErr   error
	stdout    []byte
	stdoutErr error
	stderr    []byte
	stdinErr  error
}

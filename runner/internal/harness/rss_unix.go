//go:build !windows

package harness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// RunProcess executes a child process on Unix (Linux/macOS) in its own process group so
// timeouts terminate the entire descendant tree. On Linux the isolated launcher
// also supplies a verified bound on any pre-exec RSS contribution.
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

	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	start := time.Now()
	child, stdinPipe, stdoutPipe, stderrPipe, err := startUnixPiped(ctx, exePath, spec.Argv[1:], spec.WorkDir, buildEnvList(spec.Env, spec.UnsetEnv))
	if err != nil {
		if ctx.Err() != nil {
			return ProcessResult{TimedOut: true, ExitCode: -1, Duration: time.Since(start)}
		}
		return ProcessResult{StartErr: fmt.Errorf("start %q: %w", exePath, err)}
	}
	defer stdoutPipe.Close()
	defer stderrPipe.Close()
	defer stdinPipe.Close()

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
		so := <-stdoutCh
		se := <-stderrCh
		code, peak, _ := child.wait()
		closeStdin()
		stdinErr := <-stdinErrCh
		waitCh <- waitOutcome{
			peakRSS:   peak,
			exitCode:  code,
			stdout:    so.data,
			stdoutErr: so.err,
			stderr:    se,
			stdinErr:  stdinErr,
		}
	}()

	res := ProcessResult{PreExecRSSBoundBytes: child.preExecBound, ExitCode: -1}
	select {
	case out := <-waitCh:
		res.Duration = time.Since(start)
		res.PeakRSSBytes = out.peakRSS
		res.ExitCode = out.exitCode
		res.Stdout = out.stdout
		res.StdoutErr = out.stdoutErr
		res.Stderr = out.stderr
		res.StdinWriteErr = out.stdinErr
	case <-ctx.Done():
		res.TimedOut = true
		child.kill()
		closeStdin()
		select {
		case out := <-waitCh:
			res.PeakRSSBytes = out.peakRSS
			res.ExitCode = out.exitCode
			res.Stdout = out.stdout
			res.StdoutErr = out.stdoutErr
			res.Stderr = out.stderr
			res.StdinWriteErr = out.stdinErr
		case <-time.After(2 * time.Second):
		}
		res.Duration = time.Since(start)
	}

	return res
}

type waitOutcome struct {
	peakRSS   uint64
	exitCode  int
	stdout    []byte
	stdoutErr error
	stderr    []byte
	stdinErr  error
}

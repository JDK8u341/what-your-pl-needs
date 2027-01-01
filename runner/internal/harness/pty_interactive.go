package harness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

type ptyBackend interface {
	io.Reader
	io.Writer
	Resize(cols, rows int) error
	SignalTerm() error
	Kill() error
	WaitProcess() (exitCode int, peakRSS uint64, err error)
	ClosePipeReaders()
}

// PTYSession manages a live child process attached to a real OS pseudo-terminal
// (ConPTY on Windows, /dev/ptmx on POSIX) and feeds output into a pure-Go VT100 emulator.
type PTYSession struct {
	ctx     context.Context
	cancel  context.CancelFunc
	backend ptyBackend
	vt      *VT100
	start   time.Time

	mu        sync.Mutex
	rawBuf    bytes.Buffer
	lastByte  time.Time
	outputEOF bool
	waitDone  bool
	exitCode  int
	peakRSS   uint64
	timedOut  bool

	changedCh chan struct{}
	drainDone chan struct{}
	procDone  chan struct{}
}

// StartPTY launches a child process inside a real pseudo-terminal.
func StartPTY(ctx context.Context, spec suites.PTYRunSpec) (*PTYSession, error) {
	if len(spec.Argv) == 0 {
		return nil, fmt.Errorf("empty argv")
	}
	cols := spec.Cols
	if cols <= 0 {
		cols = 80
	}
	rows := spec.Rows
	if rows <= 0 {
		rows = 24
	}

	var sessCtx context.Context
	var cancel context.CancelFunc
	if spec.Timeout > 0 {
		sessCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	} else {
		sessCtx, cancel = context.WithCancel(ctx)
	}

	backend, err := startPTYPlatform(sessCtx, spec, cols, rows)
	if err != nil {
		cancel()
		return nil, err
	}

	s := &PTYSession{
		ctx:       sessCtx,
		cancel:    cancel,
		backend:   backend,
		start:     time.Now(),
		changedCh: make(chan struct{}),
		drainDone: make(chan struct{}),
		procDone:  make(chan struct{}),
	}

	s.vt = NewVT100(cols, rows, func(reply []byte) {
		_, _ = s.backend.Write(reply)
	})

	go s.drainLoop()
	go s.waitLoop()
	go s.watchTimeout()

	return s, nil
}

func (s *PTYSession) broadcastLocked() {
	close(s.changedCh)
	s.changedCh = make(chan struct{})
}

func (s *PTYSession) drainLoop() {
	defer close(s.drainDone)
	buf := make([]byte, 4096)
	for {
		n, err := s.backend.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			s.vt.Write(chunk)
			s.mu.Lock()
			if s.rawBuf.Len() < 4*1024*1024 {
				s.rawBuf.Write(chunk)
			}
			s.lastByte = time.Now()
			s.broadcastLocked()
			s.mu.Unlock()
		}
		if err != nil {
			s.mu.Lock()
			s.outputEOF = true
			s.broadcastLocked()
			s.mu.Unlock()
			return
		}
	}
}

func (s *PTYSession) waitLoop() {
	defer close(s.procDone)
	code, peak, _ := s.backend.WaitProcess()
	s.mu.Lock()
	s.exitCode = code
	s.peakRSS = peak
	s.waitDone = true
	s.broadcastLocked()
	s.mu.Unlock()
}

func (s *PTYSession) watchTimeout() {
	<-s.ctx.Done()
	s.mu.Lock()
	done := s.waitDone
	if !done && s.ctx.Err() != nil {
		s.timedOut = true
	}
	s.mu.Unlock()
	if !done {
		_ = s.backend.Kill()
	}
}

// Write sends raw bytes (keystrokes/escape sequences) to the PTY stdin.
func (s *PTYSession) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	_, err := s.backend.Write(data)
	return err
}

// Resize dynamically resizes the OS PTY and VT100 grid.
func (s *PTYSession) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}
	s.vt.Resize(cols, rows)
	return s.backend.Resize(cols, rows)
}

// SyncFrame waits until PTY output has been idle for quietWindow (or process exits), bounded by maxWait.
func (s *PTYSession) SyncFrame(quietWindow, maxWait time.Duration) error {
	if quietWindow <= 0 {
		quietWindow = 40 * time.Millisecond
	}
	if maxWait <= 0 {
		maxWait = 2 * time.Second
	}
	deadline := time.Now().Add(maxWait)
	for {
		s.mu.Lock()
		last := s.lastByte
		eof := s.outputEOF
		ch := s.changedCh
		s.mu.Unlock()

		if eof {
			return nil
		}
		now := time.Now()
		if !last.IsZero() && now.Sub(last) >= quietWindow {
			return nil
		}
		if !now.Before(deadline) {
			return fmt.Errorf("SyncFrame timed out after %s waiting for PTY quiescence", maxWait)
		}

		waitDur := quietWindow
		if !last.IsZero() {
			remQuiet := quietWindow - now.Sub(last)
			if remQuiet < waitDur {
				waitDur = remQuiet
			}
		}
		remMax := time.Until(deadline)
		if remMax < waitDur {
			waitDur = remMax
		}
		if waitDur <= 0 {
			waitDur = time.Millisecond
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
		case <-s.ctx.Done():
			timer.Stop()
			return s.ctx.Err()
		}
	}
}

// WaitGrid waits until pred(Lines, cursorRow, cursorCol) returns true or timeout expires.
func (s *PTYSession) WaitGrid(pred func(lines []string, row, col int) bool, timeout time.Duration) error {
	if pred == nil {
		return fmt.Errorf("nil grid predicate")
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		// Subscribe before reading the VT grid. Otherwise a render between
		// the predicate and channel capture may close the old channel,
		// leaving this waiter asleep on the new one until its deadline.
		s.mu.Lock()
		eof := s.outputEOF
		done := s.waitDone
		ch := s.changedCh
		s.mu.Unlock()
		lines := s.vt.Lines()
		r, c := s.vt.Cursor()
		if pred(lines, r, c) {
			return nil
		}

		if eof && done {
			// Re-check once after final drain.
			lines = s.vt.Lines()
			r, c = s.vt.Cursor()
			if pred(lines, r, c) {
				return nil
			}
			return fmt.Errorf("PTY exited before grid predicate matched\nsnapshot:\n%s", s.vt.Snapshot())
		}

		rem := time.Until(deadline)
		if rem <= 0 {
			return fmt.Errorf("WaitGrid timed out after %s\nsnapshot:\n%s", timeout, s.vt.Snapshot())
		}
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
		case <-s.ctx.Done():
			timer.Stop()
			return s.ctx.Err()
		}
	}
}

func (s *PTYSession) Lines() []string    { return s.vt.Lines() }
func (s *PTYSession) Cursor() (int, int) { return s.vt.Cursor() }
func (s *PTYSession) Snapshot() string   { return s.vt.Snapshot() }
func (s *PTYSession) InAltScreen() bool  { return s.vt.InAltScreen() }
func (s *PTYSession) SignalTerm() error  { return s.backend.SignalTerm() }
func (s *PTYSession) Kill() error        { return s.backend.Kill() }
func (s *PTYSession) RawOutput() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.rawBuf.Bytes()...)
}

// Wait waits for the PTY process exit and output pipe EOF, returning final rendered state & metrics.
func (s *PTYSession) Wait(timeout time.Duration) suites.PTYOutcome {
	defer s.cancel()

	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}

	select {
	case <-s.procDone:
	case <-timer:
		s.mu.Lock()
		s.timedOut = true
		s.mu.Unlock()
		_ = s.backend.Kill()
		select {
		case <-s.procDone:
		case <-time.After(2 * time.Second):
		}
	}

	select {
	case <-s.drainDone:
	case <-time.After(2 * time.Second):
		s.backend.ClosePipeReaders()
		<-s.drainDone
	}
	s.backend.ClosePipeReaders()

	s.mu.Lock()
	out := suites.PTYOutcome{
		ExitCode:             s.exitCode,
		Duration:             time.Since(s.start),
		PeakRSSBytes:         s.peakRSS,
		PreExecRSSBoundBytes: backendRSSBound(s.backend),
		TimedOut:             s.timedOut,
		Lines:                s.vt.Lines(),
		InAltScreen:          s.vt.InAltScreen(),
		Snapshot:             s.vt.Snapshot(),
		RawOutput:            append([]byte(nil), s.rawBuf.Bytes()...),
	}
	out.CursorRow, out.CursorCol = s.vt.Cursor()
	s.mu.Unlock()
	return out
}

// RunPTY runs a full interactive PTY session, executing spec.Script (or writing InitialInput)
// and collecting final VT100 grid state, exit code, duration, and PeakRSSBytes.
func RunPTY(ctx context.Context, spec suites.PTYRunSpec) suites.PTYOutcome {
	sess, err := StartPTY(ctx, spec)
	if err != nil {
		return suites.PTYOutcome{StartErr: err, ExitCode: -1}
	}

	var scriptErr error
	if spec.Script != nil {
		scriptErr = spec.Script(sess)
	} else if len(spec.InitialInput) > 0 {
		scriptErr = sess.Write(spec.InitialInput)
	}

	waitTimeout := spec.Timeout
	if waitTimeout <= 0 {
		waitTimeout = 10 * time.Second
	}
	out := sess.Wait(waitTimeout)
	out.ScriptErr = scriptErr
	return out
}

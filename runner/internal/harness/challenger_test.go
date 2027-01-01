package harness

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

// TestChallengerHelperProcess is a subprocess entrypoint for isolated panic/crash/PTY probes.
func TestChallengerHelperProcess(t *testing.T) {
	if os.Getenv("WYPN_CHALLENGER_HELPER") != "1" {
		return
	}
	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx >= len(args) {
		os.Exit(0)
	}
	mode := args[idx]

	switch mode {
	case "emit-lines-fast":
		// Emit 2000 lines rapidly then exit 0.
		for i := 0; i < 2000; i++ {
			fmt.Printf("line-%05d payload=abcdefghijklmnopqrstuvwxyz\n", i)
		}
		os.Exit(0)

	case "emit-lines-100k":
		// Emit 100,000 lines (~10 MiB > maxManagedStdoutBytes=8MiB) then exit 0.
		line := strings.Repeat("A", 100)
		for i := 0; i < 100000; i++ {
			fmt.Printf("%06d:%s\n", i, line)
		}
		os.Exit(0)

	case "pty-fast-exit":
		fmt.Print("hi\r\n")
		os.Exit(0)

	case "probe-slow-sub-unsub":
		// Runs in-subprocess so a `send on closed channel` panic in emitLineLocked's
		// fallback goroutine fails cleanly without aborting the parent `go test` process.
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		errR, errW := io.Pipe()
		b := &mockPipeBackend{
			stdinW:  inW,
			stdoutR: outR,
			stderrR: errR,
		}
		_ = inR
		mp := &ManagedProcess{
			ctx:         context.Background(),
			cancel:      func() {},
			backend:     b,
			start:       time.Now(),
			changedCh:   make(chan struct{}),
			subscribers: make(map[int]chan string),
			stdoutDone:  make(chan struct{}),
			stderrDone:  make(chan struct{}),
			exitDone:    make(chan struct{}),
		}
		go mp.drainStdout()
		go mp.drainStderr()
		go mp.watchExit()

		ch, unsub := mp.subscribeLines()
		_ = ch // intentionally do not drain so the 256-entry channel fills up!

		// Emit 1000 lines rapidly (> 256 channel capacity) to trigger fallback goroutines,
		// then immediately call unsub() and close stdout concurrently.
		var wErr error
		go func() {
			var buf bytes.Buffer
			for i := 0; i < 1000; i++ {
				fmt.Fprintf(&buf, "burst-line-%04d\n", i)
			}
			_, wErr = outW.Write(buf.Bytes())
			time.Sleep(5 * time.Millisecond)
			_ = outW.Close()
			_ = errW.Close()
			b.finish(0, 0, nil)
		}()

		time.Sleep(10 * time.Millisecond)
		unsub()
		mp.Wait(3 * time.Second)
		if wErr != nil {
			fmt.Fprintf(os.Stderr, "write err: %v\n", wErr)
			os.Exit(3)
		}
		os.Exit(0)

	default:
		os.Exit(2)
	}
}

type mockPipeBackend struct {
	stdinW  io.WriteCloser
	stdoutR io.ReadCloser
	stderrR io.ReadCloser
	done    chan struct{}
	once    sync.Once
	code    int
	peak    uint64
	err     error
}

func (m *mockPipeBackend) init() {
	m.once.Do(func() { m.done = make(chan struct{}) })
}

func (m *mockPipeBackend) finish(code int, peak uint64, err error) {
	m.init()
	m.code = code
	m.peak = peak
	m.err = err
	close(m.done)
}

func (m *mockPipeBackend) StdoutReader() io.ReadCloser { return m.stdoutR }
func (m *mockPipeBackend) StderrReader() io.ReadCloser { return m.stderrR }
func (m *mockPipeBackend) StdinWriter() io.WriteCloser { return m.stdinW }
func (m *mockPipeBackend) SignalTerm() error           { return nil }
func (m *mockPipeBackend) Kill() error                 { return nil }
func (m *mockPipeBackend) WaitExit() (int, uint64, error) {
	m.init()
	<-m.done
	return m.code, m.peak, m.err
}

func challengerHelperCmd(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return []string{exe, "-test.run=^TestChallengerHelperProcess$", "--"}
}

// Probe 1: ManagedProcess line subscriber concurrency, deadlock on >256 pre-buffered lines,
// send-on-closed-channel panic with slow subscriber + unsub/EOF, and unbounded lines memory.
func TestChallengerManagedProcessSubscriberAndMemory(t *testing.T) {
	t.Run("slow_subscriber_concurrent_unsub_no_panic", func(t *testing.T) {
		cmdArgs := append(challengerHelperCmd(t), "probe-slow-sub-unsub")
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
		cmd.Env = append(os.Environ(), "WYPN_CHALLENGER_HELPER=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("ManagedProcess slow subscriber + unsub failed/panicked: %v\noutput:\n%s", err, string(out))
		}
	})

	t.Run("subscribe_after_gt256_lines_no_deadlock", func(t *testing.T) {
		baseCmd := challengerHelperCmd(t)
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "emit-lines-fast"),
			Env:  map[string]string{"WYPN_CHALLENGER_HELPER": "1"},
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		deadlocked := false
		defer func() {
			_ = mp.Kill()
			if !deadlocked {
				mp.Wait(2 * time.Second)
			}
		}()

		// Wait until child exits and > 256 lines are buffered in mp.lines.
		select {
		case <-mp.stdoutDone:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for emit-lines-fast stdout")
		}

		subDone := make(chan struct{})
		go func() {
			ch, unsub := mp.subscribeLines()
			defer unsub()
			count := 0
			for range ch {
				count++
			}
			close(subDone)
		}()

		select {
		case <-subDone:
		case <-time.After(2 * time.Second):
			deadlocked = true
			t.Fatal("DEADLOCK: subscribeLines() blocked holding m.mu.Lock() when >256 lines were already buffered")
		}
	})

	t.Run("line_buffer_memory_bounded", func(t *testing.T) {
		baseCmd := challengerHelperCmd(t)
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "emit-lines-100k"),
			Env:  map[string]string{"WYPN_CHALLENGER_HELPER": "1"},
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		out := mp.Wait(10 * time.Second)
		if out.ExitCode != 0 {
			t.Fatalf("emit-lines-100k failed: %+v", out)
		}
		mp.mu.Lock()
		lineCount := len(mp.lines)
		stdoutLen := mp.stdoutBuf.Len()
		mp.mu.Unlock()
		if stdoutLen > maxManagedStdoutBytes {
			t.Fatalf("stdoutBuf exceeded cap: %d > %d", stdoutLen, maxManagedStdoutBytes)
		}
		// Total output is ~10.8 MiB (100,000 lines * 108B), exceeding maxManagedStdoutBytes (8 MiB).
		// WaitReadyLine / subscribeLines only ever needs bounded lines, yet m.lines retains all 100k strings!
		if lineCount >= 90000 {
			t.Fatalf("unbounded line buffer retention: mp.lines grew to %d entries (~%d MiB) despite stdoutBuf cap %d bytes",
				lineCount, (lineCount*108)/(1024*1024), maxManagedStdoutBytes)
		}
	})
}

// Probe 2: Concurrent Kill()/Resize() vs WaitExit()/WaitProcess() stress on ManagedProcess & PTYSession
// (exercises winManagedBackend and winPTYBackend on Windows).
func TestChallengerConcurrentKillResizeVsWait(t *testing.T) {
	baseCmd := challengerHelperCmd(t)
	env := map[string]string{"WYPN_CHALLENGER_HELPER": "1"}

	t.Run("managed_proc_concurrent_kill_vs_wait", func(t *testing.T) {
		const iters = 40
		for i := 0; i < iters; i++ {
			mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
				Argv: append(append([]string(nil), baseCmd...), "pty-fast-exit"),
				Env:  env,
			})
			if err != nil {
				t.Fatalf("iter %d StartManagedProc: %v", i, err)
			}
			var wg sync.WaitGroup
			startGate := make(chan struct{})
			for g := 0; g < 2; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-startGate
					_ = mp.Kill()
				}()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startGate
				_ = mp.Wait(3 * time.Second)
			}()
			close(startGate)
			wg.Wait()
		}
	})

	t.Run("pty_concurrent_kill_resize_vs_wait", func(t *testing.T) {
		const iters = 15
		for i := 0; i < iters; i++ {
			sess, err := StartPTY(context.Background(), suites.PTYRunSpec{
				Argv:    append(append([]string(nil), baseCmd...), "pty-fast-exit"),
				Env:     env,
				Cols:    80,
				Rows:    24,
				Timeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatalf("iter %d StartPTY: %v", i, err)
			}
			var wg sync.WaitGroup
			startGate := make(chan struct{})
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-startGate
				for k := 0; k < 5; k++ {
					_ = sess.Resize(60+k, 20+k)
				}
			}()
			go func() {
				defer wg.Done()
				<-startGate
				_ = sess.Kill()
			}()
			go func() {
				defer wg.Done()
				<-startGate
				_ = sess.Wait(3 * time.Second)
			}()
			close(startGate)
			wg.Wait()
		}
	})
}

// Probe 3: ringbuf_c_helper.c malformed header / underflow fuzzing.
func TestChallengerRingbufCHelperMalformedHeaders(t *testing.T) {
	helperBin, err := BuildEmbeddedRingbufHelper()
	if err != nil {
		t.Fatalf("BuildEmbeddedRingbufHelper: %v", err)
	}

	const totalSize = 1048576
	const hdrSize = 64

	type fuzzCase struct {
		name     string
		mode     string
		syncMode string
		mutate   func(buf []byte)
	}

	cases := []fuzzCase{
		{
			name: "consume_mmap_cap_zero", mode: "consume", syncMode: "mmap-atomic",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[16:24], 0)
				binary.LittleEndian.PutUint64(b[24:32], 16)
				binary.LittleEndian.PutUint64(b[32:40], 0)
			},
		},
		{
			name: "produce_mmap_cap_zero", mode: "produce", syncMode: "mmap-atomic",
			mutate: func(b []byte) { binary.LittleEndian.PutUint64(b[16:24], 0) },
		},
		{
			name: "consume_filelock_cap_zero", mode: "consume", syncMode: "file-lock",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[12:16], 1)
				binary.LittleEndian.PutUint64(b[16:24], 0)
				binary.LittleEndian.PutUint64(b[24:32], 16)
				binary.LittleEndian.PutUint64(b[32:40], 0)
			},
		},
		{
			name: "consume_mmap_cap_4_underflow", mode: "consume", syncMode: "mmap-atomic",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[16:24], 4)
				binary.LittleEndian.PutUint64(b[24:32], 16)
				binary.LittleEndian.PutUint64(b[32:40], 0)
			},
		},
		{
			name: "consume_mmap_cap_1GiB_oob", mode: "consume", syncMode: "mmap-atomic",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[16:24], 1<<30)
				binary.LittleEndian.PutUint64(b[24:32], 50000000)
				binary.LittleEndian.PutUint64(b[32:40], 40000000)
			},
		},
		{
			name: "consume_mmap_head_lt_tail", mode: "consume", syncMode: "mmap-atomic",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[24:32], 0)
				binary.LittleEndian.PutUint64(b[32:40], 100)
			},
		},
		{
			name: "produce_mmap_head_minus_tail_gt_cap", mode: "produce", syncMode: "mmap-atomic",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[24:32], 2*totalSize)
				binary.LittleEndian.PutUint64(b[32:40], 0)
			},
		},
		{
			name: "consume_bad_version", mode: "consume", syncMode: "mmap-atomic",
			mutate: func(b []byte) { binary.LittleEndian.PutUint32(b[8:12], 99) },
		},
		{
			name: "consume_sync_mode_mismatch", mode: "consume", syncMode: "file-lock",
			mutate: func(b []byte) { binary.LittleEndian.PutUint32(b[12:16], 0) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ringFile := filepath.Join(dir, "ring.dat")
			outSHA := filepath.Join(dir, "out.sha")

			buf := make([]byte, totalSize)
			copy(buf[0:8], "WYPNRING")
			binary.LittleEndian.PutUint32(buf[8:12], 1)
			binary.LittleEndian.PutUint32(buf[12:16], 0)
			binary.LittleEndian.PutUint64(buf[16:24], totalSize-hdrSize)
			tc.mutate(buf)
			if err := os.WriteFile(ringFile, buf, 0o644); err != nil {
				t.Fatalf("write ring file: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, helperBin,
				"--ring-file", ringFile,
				"--mode", tc.mode,
				"--sync-mode", tc.syncMode,
				"--count", "1",
				"--seed", "1",
				"--out-sha", outSHA,
			)
			out, runErr := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("ringbuf_c_helper hung/timed out on %s (output=%q)", tc.name, string(out))
			}
			if runErr == nil {
				t.Fatalf("expected non-zero exit on %s, got exit 0 (output=%q)", tc.name, string(out))
			}
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				code := exitErr.ExitCode()
				// On Windows, 0xC0000094 = 3221225620 / -1073741676 (integer div by zero),
				// 0xC0000005 = 3221225477 / -1073741819 (access violation).
				// Clean exit codes are small positive values (e.g. 1 or 2).
				if code < 0 || code > 127 {
					t.Fatalf("CRASH on %s: exitCode=%d (0x%x) output=%q", tc.name, code, uint32(code), string(out))
				}
				if runtime.GOOS != "windows" && exitErr.ProcessState != nil && !exitErr.ProcessState.Exited() {
					t.Fatalf("CRASH (signal) on %s: %v output=%q", tc.name, runErr, string(out))
				}
			}
		})
	}
}

// Probe 5: FaultProxy TCP connection FD leak / Close deadlock on client RST & VT100 adversarial parser probes.
func TestChallengerFaultProxyAndVT100Probes(t *testing.T) {
	t.Run("fault_proxy_tcp_rst_does_not_leak_or_hang_close", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		srvGotConn := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			srvGotConn <- c
			// Server reads until peer closes/resets (standard server behavior).
			buf := make([]byte, 64)
			for {
				if _, rerr := c.Read(buf); rerr != nil {
					_ = c.Close()
					return
				}
			}
		}()

		fp, err := StartFaultProxy(FaultProxyConfig{
			Network:    "tcp",
			TargetAddr: ln.Addr().String(),
			Seed:       1,
		})
		if err != nil {
			t.Fatalf("StartFaultProxy: %v", err)
		}

		conn, err := net.DialTimeout("tcp", fp.Addr(), 2*time.Second)
		if err != nil {
			_ = fp.Close()
			t.Fatalf("dial: %v", err)
		}
		_, _ = conn.Write([]byte("PING\n"))

		var srvConn net.Conn
		select {
		case srvConn = <-srvGotConn:
		case <-time.After(2 * time.Second):
			_ = conn.Close()
			_ = fp.Close()
			t.Fatal("server did not accept connection")
		}
		defer srvConn.Close()

		// Abrupt client RST (non-EOF error in proxyTCPStream c2s):
		// c2s exits, untrackConn removes BOTH clientConn and serverConn from p.conns WITHOUT closing them,
		// leaving s2c blocked forever on serverConn.Read -> fp.Close() hangs on p.wg.Wait()!
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		_ = conn.Close()

		time.Sleep(50 * time.Millisecond)

		closeDone := make(chan struct{})
		go func() {
			_ = fp.Close()
			close(closeDone)
		}()

		select {
		case <-closeDone:
		case <-time.After(2 * time.Second):
			// Unblock server side so goroutine exits, then fail test.
			_ = srvConn.Close()
			t.Fatal("DEADLOCK / FD LEAK: FaultProxy.Close() hung because proxyTCPStream untracked & leaked serverConn without closing it on client RST")
		}
	})

	t.Run("vt100_adversarial_escape_fuzz", func(t *testing.T) {
		vt := NewVT100(80, 24, nil)
		// Huge CSI parameter + 5000 semicolons + split UTF-8 + unterminated OSC + 1-col wide rune.
		vt.Write([]byte("\x1b[99999999999999999999;99999999999999999999H"))
		vt.Write([]byte("\x1b[" + strings.Repeat(";", 2000) + "H"))
		vt.Write([]byte("\x1b]0;unterminated"))
		vt.Write([]byte("\x07OK"))
		vt.Resize(1, 1)
		vt.Write([]byte("🚀"))
		if len(vt.Lines()) != 1 {
			t.Fatalf("unexpected line count: %d", len(vt.Lines()))
		}
	})
}

// Deterministically simulate output/notification arriving while the caller's
// predicate is checking the old grid. WaitGrid must observe the already
// signaled generation rather than charging its full timeout to the SUT.
func TestPTYWaitGridDoesNotMissRenderBetweenPredicateAndSubscription(t *testing.T) {
	s := &PTYSession{ctx: context.Background(), changedCh: make(chan struct{}), vt: NewVT100(20, 4, nil)}
	attempts := 0
	start := time.Now()
	err := s.WaitGrid(func(lines []string, row, col int) bool {
		attempts++
		if attempts == 1 {
			s.vt.Write([]byte("READY"))
			s.mu.Lock()
			s.broadcastLocked()
			s.mu.Unlock()
			return false
		}
		return strings.Contains(lines[0], "READY")
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("lost render wake: %v", elapsed)
	}
}

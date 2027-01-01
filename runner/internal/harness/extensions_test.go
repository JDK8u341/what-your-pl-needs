package harness

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/fixtures"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

// TestExtHelperProcess is a subprocess entrypoint for M1 harness extension tests.
func TestExtHelperProcess(t *testing.T) {
	if os.Getenv("WYPN_EXT_HELPER") != "1" {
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
	rest := args[idx+1:]

	switch mode {
	case "ready-server":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
			os.Exit(2)
		}
		defer ln.Close()
		// SignalTerm sends SIGTERM as well as stdin EOF on POSIX. Install
		// the graceful handler before declaring the test server ready.
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		defer signal.Stop(term)
		fmt.Printf("READY %s\n", ln.Addr().String())
		_ = os.Stdout.Sync()

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					sc := bufio.NewScanner(c)
					for sc.Scan() {
						line := sc.Text()
						switch line {
						case "PING":
							_, _ = io.WriteString(c, "PONG\n")
						case "PREPARE":
							_, _ = io.WriteString(c, "PREPARE_OK\n")
						default:
							_, _ = io.WriteString(c, "ECHO:"+line+"\n")
						}
					}
				}(conn)
			}
		}()

		stdinEOF := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(stdinEOF) }()
		select {
		case <-stdinEOF:
		case <-term:
		}
		_ = ln.Close()
		wg.Wait()
		os.Exit(0)

	case "udp-echo-server":
		addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
		if err != nil {
			os.Exit(2)
		}
		pc, err := net.ListenUDP("udp", addr)
		if err != nil {
			os.Exit(2)
		}
		defer pc.Close()
		fmt.Printf("READY %s\n", pc.LocalAddr().String())
		_ = os.Stdout.Sync()

		go func() {
			buf := make([]byte, 4096)
			for {
				n, raddr, err := pc.ReadFromUDP(buf)
				if err != nil {
					return
				}
				_, _ = pc.WriteToUDP(buf[:n], raddr)
			}
		}()
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = pc.Close()
		os.Exit(0)

	case "early-exit":
		fmt.Fprint(os.Stderr, "fatal boot diagnostic\n")
		os.Exit(7)

	case "eof-no-ready":
		fmt.Fprint(os.Stdout, "booting...\n")
		fmt.Fprint(os.Stderr, "closed stdout early\n")
		_ = os.Stdout.Close()
		time.Sleep(300 * time.Millisecond)
		os.Exit(0)

	case "bad-ready-port":
		fmt.Fprint(os.Stdout, "READY 127.0.0.1:0\n")
		time.Sleep(2 * time.Second)
		os.Exit(0)

	case "hold-sandbox-file":
		f, err := os.OpenFile("locked.tmp", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open locked.tmp: %v\n", err)
			os.Exit(2)
		}
		_, _ = f.WriteString("locked")
		if len(rest) > 0 {
			_ = os.WriteFile(rest[0], []byte(strconv.Itoa(os.Getpid())), 0o644)
		}
		fmt.Fprint(os.Stdout, "READY 127.0.0.1:12345\n")
		time.Sleep(10 * time.Second)
		_ = f.Close()
		os.Exit(0)

	case "stubborn-ignore-stdin":
		fmt.Fprint(os.Stdout, "READY 127.0.0.1:12346\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		time.Sleep(10 * time.Second)
		os.Exit(0)

	case "maelstrom-node":
		var nodeID string
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var outMu sync.Mutex
		sendMsg := func(msg MaelstromMessage) {
			b, _ := json.Marshal(msg)
			outMu.Lock()
			fmt.Println(string(b))
			outMu.Unlock()
		}
		for sc.Scan() {
			var msg MaelstromMessage
			if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
				continue
			}
			typ, _ := msg.Body["type"].(string)
			msgID, _ := toInt64(msg.Body["msg_id"])
			switch typ {
			case "init":
				nodeID, _ = msg.Body["node_id"].(string)
				if _, err := os.Stat("state.txt"); os.IsNotExist(err) {
					_ = os.WriteFile("state.txt", []byte("init:"+nodeID+"\n"), 0o644)
				}
				sendMsg(MaelstromMessage{
					Src:  nodeID,
					Dest: msg.Src,
					Body: map[string]any{
						"type":        "init_ok",
						"in_reply_to": msgID,
					},
				})
			case "ping_peer":
				target, _ := msg.Body["target"].(string)
				sendMsg(MaelstromMessage{
					Src:  nodeID,
					Dest: target,
					Body: map[string]any{
						"type":   "peer_ping",
						"from":   nodeID,
						"orig":   msg.Src,
						"req_id": msgID,
					},
				})
			case "peer_ping":
				f, err := os.OpenFile("state.txt", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err == nil {
					_, _ = fmt.Fprintf(f, "pong_from=%s\n", msg.Src)
					_ = f.Close()
				}
				orig, _ := msg.Body["orig"].(string)
				reqID, _ := toInt64(msg.Body["req_id"])
				sendMsg(MaelstromMessage{
					Src:  nodeID,
					Dest: orig,
					Body: map[string]any{
						"type":        "ping_peer_ok",
						"in_reply_to": reqID,
						"responder":   nodeID,
					},
				})
			case "get_state":
				stBytes, _ := os.ReadFile("state.txt")
				sendMsg(MaelstromMessage{
					Src:  nodeID,
					Dest: msg.Src,
					Body: map[string]any{
						"type":        "state_ok",
						"in_reply_to": msgID,
						"state":       string(stBytes),
					},
				})
			}
		}
		os.Exit(0)

	case "pty-echo-dsr":
		restore := enableRawTerminalForTest()
		defer restore()

		// Emit OSC title + unknown DEC private mode + CJK/Emoji + move to row 3 col 5 + DSR \x1b[6n.
		fmt.Print("\x1b]0;WYPN-Title\x07\x1b[?25l\x1b[?9001hLine1: 日本語 🚀\r\n")
		fmt.Print("\x1b[3;5H\x1b[6n")
		_ = os.Stdout.Sync()

		// Read DSR reply `\x1b[...R` then handle 'r' (print size) and 'q' (quit).
		var dsrBuf []byte
		buf := make([]byte, 1)
		for len(dsrBuf) < 32 {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				dsrBuf = append(dsrBuf, buf[0])
				if buf[0] == 'R' {
					break
				}
			}
			if err != nil {
				break
			}
		}
		escaped := strings.ReplaceAll(string(dsrBuf), "\x1b", "<ESC>")
		fmt.Printf("\x1b[2;1HDSR=%s\r\n", escaped)
		_ = os.Stdout.Sync()

		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				break
			}
			if n > 0 && buf[0] == 'r' {
				c, r := getTerminalSizeForTest()
				fmt.Printf("\x1b[3;1HSIZE=%dx%d\r\n", c, r)
				_ = os.Stdout.Sync()
			}
			if n > 0 && buf[0] == 'q' {
				break
			}
		}
		fmt.Print("\x1b[?25h")
		os.Exit(0)

	default:
		os.Exit(2)
	}
}

func extHelperCmd(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return []string{exe, "-test.run=^TestExtHelperProcess$", "--"}
}

func TestCustomRunLifecycleCleanupScalingAndRepro(t *testing.T) {
	baseCmd := extHelperCmd(t)
	reproRoot := filepath.Join(t.TempDir(), ".wypn-repro")
	cfg := &config.Config{
		Language:  config.LanguageConfig{Name: "ExtHelper"},
		Lifecycle: config.LifecycleConfig{RunCmd: baseCmd},
		Env:       map[string]string{"WYPN_EXT_HELPER": "1"},
		BaseDir:   t.TempDir(),
	}
	r := NewRunner(cfg, RunOptions{SkipCalibrate: true, ReproDir: reproRoot})

	// 1. ValidateTestCase structural invariant: CustomRun + ScalingSpec requires SmallCustomRun.
	badTC := suites.TestCase{
		Name:      "bad-scaling-custom",
		Category:  suites.CategoryStress,
		CustomRun: func(ctx suites.CustomRunContext) suites.CustomRunResult { return suites.CustomRunResult{Passed: true} },
		Stress: &suites.StressSpec{
			Scaling: &suites.ScalingSpec{MaxRatio: 5.0},
		},
	}
	if err := suites.ValidateTestCase(99, badTC); err == nil {
		t.Fatal("expected ValidateTestCase to reject CustomRun + ScalingSpec without SmallCustomRun")
	}

	// 2. Early return leaves open ManagedProc holding a sandbox file -> harness MUST kill+wait it BEFORE
	// prepareSandbox cleanup() runs (no Windows ERROR_SHARING_VIOLATION / no leaked process / Notes+Subcalls in repro).
	pidFile := filepath.Join(t.TempDir(), "held.pid")
	var capturedSandboxDir string
	earlyFailSuite := suites.ChallengeSuite{
		ID: 52, Slug: "http1-server", Stage: 6, HostTier: "L4+L5", HarnessMode: "net-protocol",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{{
				Name:     "early_return_cleanup",
				Category: suites.CategoryAdversarial,
				Sandbox:  true,
				CustomRun: func(cctx suites.CustomRunContext) suites.CustomRunResult {
					capturedSandboxDir = cctx.WorkDir
					if cctx.Ctx == nil || cctx.RunProcess == nil || cctx.StartManaged == nil ||
						cctx.RunPTY == nil || cctx.EnsureCCompiler == nil ||
						cctx.BuildCFixtureExec == nil || cctx.BuildCFixtureLib == nil {
						return suites.CustomRunResult{Passed: false, Message: "missing CustomRunContext fields"}
					}
					mp, err := cctx.StartManaged(suites.ManagedProcSpec{
						Argv: append(append([]string(nil), cctx.BaseCmd...), "hold-sandbox-file", pidFile),
					})
					if err != nil {
						return suites.CustomRunResult{Passed: false, Message: err.Error()}
					}
					if _, err := mp.WaitReadyLine("READY ", 5*time.Second); err != nil {
						return suites.CustomRunResult{Passed: false, Message: err.Error()}
					}
					// Intentionally return early WITHOUT calling mp.Kill()/Wait()!
					return suites.CustomRunResult{
						Passed:       false,
						Message:      "intentional early failure",
						ExitCode:     1,
						Duration:     25 * time.Millisecond,
						ExpectedText: "clean response",
						ActualBytes:  []byte("bad response\n"),
						Stderr:       []byte("server diag\n"),
						Notes:        []string{"custom-note-alpha", "custom-note-beta"},
						Subcalls: []suites.CustomSubcall{{
							Index:    1,
							Command:  []string{"client", "probe"},
							ExitCode: 1,
							Duration: 10 * time.Millisecond,
							Stdout:   []byte("sub-out"),
						}},
					}
				},
			}}
		},
	}

	cr := r.RunSuite(context.Background(), earlyFailSuite, Baseline{})
	if cr.Status != StatusFailGate1 {
		t.Fatalf("expected FAIL_GATE1, got %s", cr.Status)
	}
	if _, err := os.Stat(capturedSandboxDir); !os.IsNotExist(err) {
		t.Fatalf("sandbox dir %q still exists after CustomRun cleanup (err=%v)", capturedSandboxDir, err)
	}
	// Verify repro bundle contains Notes and Subcalls.
	metaBytes, err := os.ReadFile(filepath.Join(cr.Cases[0].ReproDir, "meta.json"))
	if err != nil {
		t.Fatalf("read meta.json: %v", err)
	}
	var meta ReproMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatalf("unmarshal meta.json: %v", err)
	}
	if len(meta.Subcalls) != 1 || meta.Subcalls[0].Index != 1 {
		t.Fatalf("expected 1 subcall in repro meta, got %+v", meta.Subcalls)
	}
	foundNote := false
	for _, n := range meta.Notes {
		if n == "custom-note-alpha" {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("expected CustomRunResult.Notes in ReproMeta.Notes, got %v", meta.Notes)
	}

	// 3. Gate 1 MaxWorkingRSSBytes enforcement on CustomRun.
	g1RSSSuite := suites.ChallengeSuite{
		ID: 53, Slug: "rss-custom", Stage: 6, HostTier: "L4", HarnessMode: "net-protocol",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{{
				Name:               "g1_rss_cap",
				Category:           suites.CategoryAdversarial,
				MaxWorkingRSSBytes: 8 * 1024 * 1024,
				CustomRun: func(cctx suites.CustomRunContext) suites.CustomRunResult {
					return suites.CustomRunResult{
						Passed:       true,
						Message:      "ok",
						Duration:     5 * time.Millisecond,
						PeakRSSBytes: 32 * 1024 * 1024,
					}
				},
			}}
		},
	}
	crRSS := r.RunSuite(context.Background(), g1RSSSuite, Baseline{MBaseBytes: 4 * 1024 * 1024})
	if crRSS.Status != StatusFailGate1 || !strings.Contains(crRSS.Cases[0].Message, "peak RSS exceeded ceiling") {
		t.Fatalf("expected Gate 1 RSS failure on CustomRun, got %+v", crRSS)
	}

	// 4. Gate 2 ScalingSpec (SmallCustomRun N vs CustomRun 10N).
	scaleSuite := suites.ChallengeSuite{
		ID: 54, Slug: "scale-custom", Stage: 6, HostTier: "L4", HarnessMode: "net-protocol",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "smoke",
					Category: suites.CategorySmoke,
					CustomRun: func(cctx suites.CustomRunContext) suites.CustomRunResult {
						return suites.CustomRunResult{Passed: true, Message: "ok", Duration: 5 * time.Millisecond}
					},
				},
				{
					Name:     "stress_scaling",
					Category: suites.CategoryStress,
					CustomRun: func(cctx suites.CustomRunContext) suites.CustomRunResult {
						return suites.CustomRunResult{
							Passed:          true,
							Message:         "ok",
							Duration:        250 * time.Millisecond,
							PeakRSSBytes:    12 * 1024 * 1024,
							InvocationCount: 1,
						}
					},
					Stress: &suites.StressSpec{
						MaxWorkingRSSBytes: 32 * 1024 * 1024,
						Scaling: &suites.ScalingSpec{
							SmallCustomRun: func(cctx suites.CustomRunContext) suites.CustomRunResult {
								return suites.CustomRunResult{
									Passed:          true,
									Message:         "ok",
									Duration:        20 * time.Millisecond,
									PeakRSSBytes:    10 * 1024 * 1024,
									InvocationCount: 1,
								}
							},
							MaxRatio:        4.0,
							MinBaseDuration: 10 * time.Millisecond,
						},
					},
				},
			}
		},
	}
	crScale := r.RunSuite(context.Background(), scaleSuite, Baseline{})
	if crScale.Status != StatusFailGate2 || !strings.Contains(crScale.Cases[1].Message, "scaling ratio exceeded") {
		t.Fatalf("expected FAIL_GATE2 scaling failure on SmallCustomRun vs CustomRun, got %+v", crScale)
	}
}

func TestNetProtocolReadyDripHalfCloseAndFaultProxy(t *testing.T) {
	baseCmd := extHelperCmd(t)
	env := map[string]string{"WYPN_EXT_HELPER": "1"}

	// 1. WaitReadyLine fast-fails on early exit with stderr & exit code.
	t.Run("wait_ready_fast_fail_exit", func(t *testing.T) {
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "early-exit"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		defer mp.Wait(time.Second)

		start := time.Now()
		_, werr := mp.WaitReadyLine("READY ", 10*time.Second)
		elapsed := time.Since(start)
		if werr == nil {
			t.Fatal("expected WaitReadyLine to fail on early exit")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("WaitReadyLine did not fast-fail (took %s)", elapsed)
		}
		if !strings.Contains(werr.Error(), "code 7") || !strings.Contains(werr.Error(), "fatal boot diagnostic") {
			t.Fatalf("expected exit code 7 and stderr in error, got: %v", werr)
		}
	})

	// 2. WaitReadyLine fast-fails on stdout EOF and rejects port 0.
	t.Run("wait_ready_fast_fail_eof_and_bad_port", func(t *testing.T) {
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "eof-no-ready"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		_, werr := mp.WaitReadyLine("READY ", 5*time.Second)
		mp.Wait(time.Second)
		if werr == nil {
			t.Fatal("expected WaitReadyLine to fail on stdout EOF")
		}

		mp2, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "bad-ready-port"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		_, perr := mp2.WaitReadyLine("READY ", 5*time.Second)
		_ = mp2.Kill()
		mp2.Wait(time.Second)
		if perr == nil || !strings.Contains(perr.Error(), "out of valid range") {
			t.Fatalf("expected invalid port error for port 0, got: %v", perr)
		}
	})

	// 3. Ready server + DripWrite + HalfCloseWrite + FaultProxy TCP InterceptRule + SignalTerm + PeakRSS.
	t.Run("ready_drip_halfclose_tcp_intercept_and_graceful_stop", func(t *testing.T) {
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "ready-server"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		readyLine, err := mp.WaitReadyLine("READY ", 5*time.Second)
		if err != nil {
			_ = mp.Kill()
			mp.Wait(time.Second)
			t.Fatalf("WaitReadyLine: %v", err)
		}
		targetAddr, port, err := ParseReadyAddr(readyLine, "READY ")
		if err != nil || port < 1 || port > 65535 {
			t.Fatalf("ParseReadyAddr(%q): %v", readyLine, err)
		}

		var killedOnPrepare atomic.Bool
		var fp *FaultProxy
		fp, err = StartFaultProxy(FaultProxyConfig{
			Network:    "tcp",
			TargetAddr: targetAddr,
			Seed:       42,
			InterceptRules: []InterceptRule{{
				Direction:  "s2c",
				MatchBytes: []byte("PREPARE_OK"),
				Once:       true,
				OnMatch: func(dir string, payload []byte) {
					killedOnPrepare.Store(true)
					_ = mp.Kill()
				},
			}},
		})
		if err != nil {
			_ = mp.Kill()
			mp.Wait(time.Second)
			t.Fatalf("StartFaultProxy: %v", err)
		}
		defer fp.Close()

		conn, err := net.DialTimeout("tcp", fp.Addr(), 3*time.Second)
		if err != nil {
			t.Fatalf("dial proxy: %v", err)
		}
		defer conn.Close()

		if err := DripWrite(conn, []byte("PING\n"), 1, 2*time.Millisecond); err != nil {
			t.Fatalf("DripWrite: %v", err)
		}
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil || line != "PONG\n" {
			t.Fatalf("expected PONG, got (%q, %v)", line, err)
		}
		if fp.ClientToServerBytes() < 5 || fp.ServerToClientBytes() < 5 || fp.TotalBytes() < 10 {
			t.Fatalf("unexpected proxy byte counters: c2s=%d s2c=%d total=%d",
				fp.ClientToServerBytes(), fp.ServerToClientBytes(), fp.TotalBytes())
		}

		// Trigger PREPARE_OK intercept rule -> kills server synchronously.
		_, _ = io.WriteString(conn, "PREPARE\n")
		_, _ = br.ReadString('\n')
		if !killedOnPrepare.Load() {
			t.Fatal("expected InterceptRule OnMatch to fire on PREPARE_OK")
		}
		out := mp.Wait(2 * time.Second)
		if out.PeakRSSBytes == 0 {
			t.Fatalf("expected non-zero PeakRSSBytes from ManagedProcess.Wait")
		}
	})

	// 4. SignalTerm graceful exit 0 + HalfCloseWrite on direct connection.
	t.Run("signal_term_graceful_and_half_close", func(t *testing.T) {
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "ready-server"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		readyLine, err := mp.WaitReadyLine("READY ", 5*time.Second)
		if err != nil {
			_ = mp.Kill()
			mp.Wait(time.Second)
			t.Fatalf("WaitReadyLine: %v", err)
		}
		addr, _, _ := ParseReadyAddr(readyLine, "READY ")
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			_ = mp.Kill()
			t.Fatalf("dial: %v", err)
		}
		_, _ = io.WriteString(conn, "HELLO\n")
		if err := HalfCloseWrite(conn); err != nil {
			t.Fatalf("HalfCloseWrite: %v", err)
		}
		resp, _ := io.ReadAll(conn)
		_ = conn.Close()
		if string(resp) != "ECHO:HELLO\n" {
			t.Fatalf("half-close read got %q, want ECHO:HELLO\\n", string(resp))
		}
		if err := mp.SignalTerm(); err != nil {
			t.Fatalf("SignalTerm: %v", err)
		}
		out := mp.Wait(3 * time.Second)
		if out.TimedOut || out.ExitCode != 0 || out.PeakRSSBytes == 0 {
			t.Fatalf("expected clean graceful exit 0 with PeakRSS > 0, got %+v", out)
		}
	})

	// 5. UDP FaultProxy drop/dup/reorder determinism with SplitMix64.
	t.Run("udp_fault_proxy_determinism", func(t *testing.T) {
		mp, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "udp-echo-server"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartManagedProc: %v", err)
		}
		defer func() {
			_ = mp.SignalTerm()
			mp.Wait(2 * time.Second)
		}()
		readyLine, err := mp.WaitReadyLine("READY ", 5*time.Second)
		if err != nil {
			t.Fatalf("WaitReadyLine: %v", err)
		}
		targetAddr, _, _ := ParseReadyAddr(readyLine, "READY ")

		fp, err := StartFaultProxy(FaultProxyConfig{
			Network:     "udp",
			TargetAddr:  targetAddr,
			Seed:        1337,
			DropRate:    0.25,
			DupRate:     0.25,
			ReorderRate: 0.25,
			MinJitter:   time.Millisecond,
			MaxJitter:   3 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("StartFaultProxy UDP: %v", err)
		}
		defer fp.Close()

		c, err := net.Dial("udp", fp.Addr())
		if err != nil {
			t.Fatalf("dial udp proxy: %v", err)
		}
		defer c.Close()
		for i := 0; i < 20; i++ {
			_, _ = fmt.Fprintf(c, "pkt-%02d", i)
			time.Sleep(2 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond)
		if fp.PacketsForwarded() == 0 || fp.TotalBytes() == 0 {
			t.Fatalf("expected UDP FaultProxy to forward packets, got fwd=%d bytes=%d",
				fp.PacketsForwarded(), fp.TotalBytes())
		}
		if fp.PacketsDropped()+fp.PacketsDuped()+fp.PacketsReordered() == 0 {
			t.Fatalf("expected UDP FaultProxy to inject faults across 20 packets")
		}
	})
}

func TestMultiNodeSimClusterAndLinearizability(t *testing.T) {
	baseCmd := extHelperCmd(t)
	env := map[string]string{"WYPN_EXT_HELPER": "1"}

	// 1. Mode A Maelstrom cluster: init, peer routing, partition drop & heal, kill/restart preserving node_<i>/.
	t.Run("maelstrom_cluster_partition_kill_restart", func(t *testing.T) {
		workDir := t.TempDir()
		cl, err := NewCluster(context.Background(), ClusterConfig{
			NumNodes: 3,
			NodeArgv: func(nodeID, nodeDir string) []string {
				return append(append([]string(nil), baseCmd...), "maelstrom-node")
			},
			WorkDir: workDir,
			Env:     env,
			Seed:    99,
		})
		if err != nil {
			t.Fatalf("NewCluster: %v", err)
		}
		defer cl.Close()

		if err := cl.Start(context.Background()); err != nil {
			t.Fatalf("Cluster.Start: %v", err)
		}

		// Normal cross-node RPC.
		rep, err := cl.SendClientRPC(context.Background(), "c1", "n0", map[string]any{
			"type":   "ping_peer",
			"target": "n1",
		}, 3*time.Second)
		if err != nil || rep.Body["type"] != "ping_peer_ok" {
			t.Fatalf("ping_peer n0->n1 failed: rep=%+v err=%v", rep, err)
		}

		// Partition n0 away from n1/n2 -> ping_peer n0->n1 must drop & time out.
		cl.SetPartitions([][]string{{"n0"}, {"n1", "n2"}})
		_, err = cl.SendClientRPC(context.Background(), "c1", "n0", map[string]any{
			"type":   "ping_peer",
			"target": "n1",
		}, 300*time.Millisecond)
		if err == nil {
			t.Fatal("expected timeout during network partition")
		}
		cl.SetPartitions(nil)

		// Kill and restart n1, verify preserved node_n1/state.txt still contains pong_from=n0!
		if err := cl.KillNode("n1"); err != nil {
			t.Fatalf("KillNode: %v", err)
		}
		if err := cl.RestartNode(context.Background(), "n1"); err != nil {
			t.Fatalf("RestartNode: %v", err)
		}
		stRep, err := cl.SendClientRPC(context.Background(), "c1", "n1", map[string]any{
			"type": "get_state",
		}, 3*time.Second)
		if err != nil {
			t.Fatalf("get_state after restart: %v", err)
		}
		stStr, _ := stRep.Body["state"].(string)
		if !strings.Contains(stStr, "pong_from=n0") {
			t.Fatalf("expected preserved node_n1/state.txt across restart, got %q", stStr)
		}

		if err := cl.Close(); err != nil {
			t.Fatalf("Cluster.Close: %v", err)
		}
		stats := cl.Stats()
		if stats.InvocationCount != 4 || stats.PeakRSSBytes == 0 || stats.WorkloadDuration <= 0 || stats.MessagesDropped == 0 {
			t.Fatalf("unexpected cluster stats: %+v", stats)
		}
	})

	// 2. Exact Linearizability checker (valid concurrent + OutcomeInfo vs stale read).
	t.Run("linearizability_checker", func(t *testing.T) {
		validOps := []HistoryOp{
			{ClientID: "c1", Type: "write", Key: "k", Value: 1, InvokeSeq: 1, ReturnSeq: 4, Outcome: OutcomeOK},
			{ClientID: "c2", Type: "read", Key: "k", HasValue: true, Value: 1, InvokeSeq: 2, ReturnSeq: 6, Outcome: OutcomeOK},
			{ClientID: "c3", Type: "cas", Key: "k", OldValue: 1, NewValue: 2, InvokeSeq: 5, ReturnSeq: 9, Outcome: OutcomeInfo},
			{ClientID: "c4", Type: "read", Key: "k", HasValue: true, Value: 2, InvokeSeq: 7, ReturnSeq: 10, Outcome: OutcomeOK},
			{ClientID: "c5", Type: "cas", Key: "k", OldValue: 1, NewValue: 99, InvokeSeq: 11, ReturnSeq: 12, Outcome: OutcomeFail},
		}
		if err := CheckLinearizability(validOps); err != nil {
			t.Fatalf("expected valid concurrent+info history to linearize, got: %v", err)
		}

		staleReadOps := []HistoryOp{
			{ClientID: "c1", Type: "write", Key: "k", Value: 1, InvokeSeq: 1, ReturnSeq: 3, Outcome: OutcomeOK},
			{ClientID: "c2", Type: "write", Key: "k", Value: 2, InvokeSeq: 4, ReturnSeq: 6, Outcome: OutcomeOK},
			// Stale read invoked AFTER write(2) returned at 6, observing old value 1 -> non-linearizable!
			{ClientID: "c3", Type: "read", Key: "k", HasValue: true, Value: 1, InvokeSeq: 7, ReturnSeq: 9, Outcome: OutcomeOK},
		}
		if err := CheckLinearizability(staleReadOps); err == nil {
			t.Fatal("expected CheckLinearizability to reject stale read after write(2) returned")
		}
	})

	// 3. Mode B ProxyCluster lifecycle & PeakRSS aggregation.
	t.Run("proxy_cluster_mode_b", func(t *testing.T) {
		pc := NewProxyCluster(nil)
		pc.MarkWorkloadStart()
		mp, err := pc.StartNode(context.Background(), "n0", suites.ManagedProcSpec{
			Argv: append(append([]string(nil), baseCmd...), "ready-server"),
			Env:  env,
		})
		if err != nil {
			t.Fatalf("StartNode: %v", err)
		}
		line, err := mp.WaitReadyLine("READY ", 5*time.Second)
		if err != nil {
			_ = pc.Shutdown(time.Second)
			t.Fatalf("WaitReadyLine: %v", err)
		}
		addr, _, _ := ParseReadyAddr(line, "READY ")
		if _, err := pc.AddProxy("p0", FaultProxyConfig{Network: "tcp", TargetAddr: addr, Seed: 1}); err != nil {
			_ = pc.Shutdown(time.Second)
			t.Fatalf("AddProxy: %v", err)
		}
		if err := pc.Shutdown(2 * time.Second); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if pc.ActiveNodeCount() != 0 {
			t.Fatalf("expected 0 active nodes after Shutdown, got %d", pc.ActiveNodeCount())
		}
		st := pc.Stats()
		if st.InvocationCount != 1 || st.PeakRSSBytes == 0 {
			t.Fatalf("unexpected ProxyCluster stats: %+v", st)
		}
	})
}

func TestVT100AndRealPTYInteractive(t *testing.T) {
	// 1. Pure-Go VT100 unit tests: OSC skipping, DEC private modes, CJK/Emoji width, alt-screen, DSR \x1b[6n.
	t.Run("vt100_unit_features", func(t *testing.T) {
		var dsrReplies [][]byte
		vt := NewVT100(10, 4, func(rep []byte) {
			dsrReplies = append(dsrReplies, append([]byte(nil), rep...))
		})
		// Split UTF-8 '日' (E6 97 A5) across Write calls, include OSC BEL & OSC ST, unknown DEC modes.
		vt.Write([]byte("\x1b]0;WindowTitle\x07\x1b]2;TitleST\x1b\\\x1b[?25l\x1b[?9001h"))
		vt.Write([]byte("AB\xe6"))
		vt.Write([]byte("\x97\xa5🚀")) // '日'(2) + '🚀'(2) at cols 2..5
		r, c := vt.Cursor()
		if r != 0 || c != 6 {
			t.Fatalf("after AB日🚀 cursor = (%d,%d), want (0,6)", r, c)
		}
		vt.Write([]byte("\x1b[3;4H\x1b[6n"))
		if len(dsrReplies) != 1 || string(dsrReplies[0]) != "\x1b[3;4R" {
			t.Fatalf("DSR replies = %q, want [\"\\x1b[3;4R\"]", dsrReplies)
		}

		// Alt screen preserves primary screen.
		vt.Write([]byte("\x1b[?1049hALT-TEXT"))
		if !vt.InAltScreen() || vt.Line(0) != "ALT-TEXT" {
			t.Fatalf("alt screen mismatch: inAlt=%v line0=%q", vt.InAltScreen(), vt.Line(0))
		}
		vt.Write([]byte("\x1b[?1049l"))
		if vt.InAltScreen() || !strings.HasPrefix(vt.Line(0), "AB日🚀") {
			t.Fatalf("primary screen restore mismatch: inAlt=%v line0=%q", vt.InAltScreen(), vt.Line(0))
		}
	})

	// 2. Real OS ConPTY (Windows) / PTY (Unix) + OSC + DSR \x1b[6n + Resize + SyncFrame + WaitGrid + PeakRSS.
	t.Run("real_pty_dsr_resize_and_teardown", func(t *testing.T) {
		baseCmd := extHelperCmd(t)
		out := RunPTY(context.Background(), suites.PTYRunSpec{
			Argv:    append(append([]string(nil), baseCmd...), "pty-echo-dsr"),
			Env:     map[string]string{"WYPN_EXT_HELPER": "1"},
			Cols:    80,
			Rows:    24,
			Timeout: 10 * time.Second,
			Script: func(sess suites.PTYController) error {
				if err := sess.WaitGrid(func(lines []string, row, col int) bool {
					return strings.Contains(lines[0], "Line1:") && len(lines) > 1 && strings.Contains(lines[1], "DSR=<ESC>[3;5R")
				}, 5*time.Second); err != nil {
					return err
				}
				if err := sess.Resize(50, 12); err != nil {
					return fmt.Errorf("Resize(50, 12): %w", err)
				}
				time.Sleep(50 * time.Millisecond)
				if err := sess.Write([]byte("r")); err != nil {
					return err
				}
				if err := sess.WaitGrid(func(lines []string, row, col int) bool {
					return len(lines) > 2 && strings.Contains(lines[2], "SIZE=50x12")
				}, 3*time.Second); err != nil {
					return err
				}
				if err := sess.SyncFrame(30*time.Millisecond, time.Second); err != nil {
					return err
				}
				if err := sess.Write([]byte("q")); err != nil {
					return err
				}
				return nil
			},
		})
		if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
			t.Fatalf("RunPTY failed: start=%v script=%v timedOut=%v exit=%d\nsnapshot:\n%s",
				out.StartErr, out.ScriptErr, out.TimedOut, out.ExitCode, out.Snapshot)
		}
		if out.PeakRSSBytes == 0 {
			t.Fatalf("expected non-zero PeakRSSBytes from PTY run")
		}
		if strings.Contains(out.Lines[0], "WYPN-Title") {
			t.Fatalf("OSC window title leaked into terminal row 0: %q", out.Lines[0])
		}
	})
}

func TestFFIAndRingbufCFixtureCompilationAndAudit(t *testing.T) {
	// 1. Compiler discovery ($CC override + default).
	cc, err := EnsureCCompiler()
	if err != nil {
		t.Fatalf("EnsureCCompiler: %v", err)
	}
	t.Logf("Discovered C compiler: %s", cc)

	// 2. Compile and run ringbuf_c_helper in BOTH mmap-atomic and file-lock modes!
	helperBin, err := BuildEmbeddedRingbufHelper()
	if err != nil {
		t.Fatalf("BuildEmbeddedRingbufHelper: %v", err)
	}
	for _, syncMode := range []string{"mmap-atomic", "file-lock"} {
		t.Run("ringbuf_"+syncMode, func(t *testing.T) {
			dir := t.TempDir()
			ringFile := filepath.Join(dir, "ring.dat")
			prodSHA := filepath.Join(dir, "prod.sha")
			consSHA := filepath.Join(dir, "cons.sha")

			var wg sync.WaitGroup
			var prodErr, consErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				cmd := exec.Command(helperBin,
					"--ring-file", ringFile,
					"--mode", "produce",
					"--sync-mode", syncMode,
					"--count", "200",
					"--seed", "4242",
					"--out-sha", prodSHA,
				)
				if out, err := cmd.CombinedOutput(); err != nil {
					prodErr = fmt.Errorf("producer failed: %v (%s)", err, string(out))
				}
			}()
			go func() {
				defer wg.Done()
				cmd := exec.Command(helperBin,
					"--ring-file", ringFile,
					"--mode", "consume",
					"--sync-mode", syncMode,
					"--count", "200",
					"--seed", "4242",
					"--out-sha", consSHA,
				)
				if out, err := cmd.CombinedOutput(); err != nil {
					consErr = fmt.Errorf("consumer failed: %v (%s)", err, string(out))
				}
			}()
			wg.Wait()
			if prodErr != nil || consErr != nil {
				t.Fatalf("ringbuf C helper (%s): prodErr=%v consErr=%v", syncMode, prodErr, consErr)
			}
			pBytes, err := os.ReadFile(prodSHA)
			if err != nil {
				t.Fatalf("read prodSHA: %v", err)
			}
			cBytes, err := os.ReadFile(consSHA)
			if err != nil {
				t.Fatalf("read consSHA: %v", err)
			}
			if !bytes.Equal(bytes.TrimSpace(pBytes), bytes.TrimSpace(cBytes)) || len(bytes.TrimSpace(pBytes)) != 64 {
				t.Fatalf("ringbuf SHA mismatch (%s): prod=%q cons=%q", syncMode, string(pBytes), string(cBytes))
			}

			// Verify canonical 64-byte header fields.
			hdr, err := os.ReadFile(ringFile)
			if err != nil || len(hdr) != 1048576 || string(hdr[:8]) != "WYPNRING" {
				t.Fatalf("unexpected ring file header: err=%v len=%d magic=%q", err, len(hdr), string(hdr[:8]))
			}
			_ = sha256.Sum256(nil)
			_ = hex.EncodeToString(nil)
		})
	}

	// 3. Compile wypn_ffi_fixture shared library + dynamically load & test all 12 contracts + wypn_reset_audit()!
	dllPath, err := BuildEmbeddedFFIFixture()
	if err != nil {
		t.Fatalf("BuildEmbeddedFFIFixture: %v", err)
	}
	if _, err := os.Stat(dllPath); err != nil {
		t.Fatalf("missing compiled shared library %q: %v", dllPath, err)
	}

	driverSrc := []byte(`
#include "wypn_ffi_fixture.h"
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#include <windows.h>
#define LOAD_LIB(p) LoadLibraryA(p)
#define LOAD_SYM(h, n) ((void*)GetProcAddress((HMODULE)(h), (n)))
#define CLOSE_LIB(h) FreeLibrary((HMODULE)(h))
#else
#include <dlfcn.h>
#define LOAD_LIB(p) dlopen((p), RTLD_NOW)
#define LOAD_SYM(h, n) dlsym((h), (n))
#define CLOSE_LIB(h) dlclose(h)
#endif

static int32_t test_cmp(const WypnSortItem* a, const WypnSortItem* b, void* ctx) {
    int asc = *(const int*)ctx;
    if (a->key < b->key) return asc ? -1 : 1;
    if (a->key > b->key) return asc ? 1 : -1;
    return 0;
}

static int64_t test_fold_step(int64_t acc, int64_t val, void* ctx) {
    int64_t mul = *(const int64_t*)ctx;
    return acc + val * mul;
}

int main(int argc, char** argv) {
    if (argc < 2) return 2;
    void* lib = LOAD_LIB(argv[1]);
    if (!lib) { fprintf(stderr, "failed to load %s\n", argv[1]); return 3; }

    double (*fn_scalar_arith)(int32_t, uint64_t, double) = (double (*)(int32_t, uint64_t, double))LOAD_SYM(lib, "wypn_scalar_arith");
    uint64_t (*fn_u64_mix)(uint64_t, uint64_t) = (uint64_t (*)(uint64_t, uint64_t))LOAD_SYM(lib, "wypn_u64_mix");
    double (*fn_struct_val)(WypnPaddedStruct) = (double (*)(WypnPaddedStruct))LOAD_SYM(lib, "wypn_struct_eval_val");
    int32_t (*fn_struct_ptr)(const WypnPaddedStruct*, WypnNestedStruct*) = (int32_t (*)(const WypnPaddedStruct*, WypnNestedStruct*))LOAD_SYM(lib, "wypn_struct_eval_ptr");
    int32_t (*fn_cstr)(const char*, char*, size_t) = (int32_t (*)(const char*, char*, size_t))LOAD_SYM(lib, "wypn_cstr_upper_len");
    uint32_t (*fn_xor)(const uint8_t*, size_t, uint8_t, uint8_t*) = (uint32_t (*)(const uint8_t*, size_t, uint8_t, uint8_t*))LOAD_SYM(lib, "wypn_bytes_xor");
    uint8_t* (*fn_alloc)(size_t, uint8_t) = (uint8_t* (*)(size_t, uint8_t))LOAD_SYM(lib, "wypn_alloc_buf");
    void (*fn_free)(uint8_t*) = (void (*)(uint8_t*))LOAD_SYM(lib, "wypn_free_buf");
    int32_t (*fn_div)(int64_t, int64_t, int64_t*, int64_t*, int32_t*) = (int32_t (*)(int64_t, int64_t, int64_t*, int64_t*, int32_t*))LOAD_SYM(lib, "wypn_out_param_div");
    int32_t (*fn_qsort)(WypnSortItem*, size_t, int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*), void*) = (int32_t (*)(WypnSortItem*, size_t, int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*), void*))LOAD_SYM(lib, "wypn_qsort_structs");
    int64_t (*fn_fold)(const int64_t*, size_t, int64_t, int64_t (*)(int64_t, int64_t, void*), void*) = (int64_t (*)(const int64_t*, size_t, int64_t, int64_t (*)(int64_t, int64_t, void*), void*))LOAD_SYM(lib, "wypn_fold_i64");
    int64_t (*fn_audit)(void) = (int64_t (*)(void))LOAD_SYM(lib, "ffi_audit_leaks");
    void (*fn_reset)(void) = (void (*)(void))LOAD_SYM(lib, "wypn_reset_audit");

    if (!fn_scalar_arith || !fn_u64_mix || !fn_struct_val || !fn_struct_ptr || !fn_cstr ||
        !fn_xor || !fn_alloc || !fn_free || !fn_div || !fn_qsort || !fn_fold || !fn_audit || !fn_reset) {
        fprintf(stderr, "missing exported symbol\n");
        return 4;
    }

    fn_reset();
    if (fabs(fn_scalar_arith(4, 8, 1.25) - 9.25) > 1e-9) return 10;
    if (fn_u64_mix(123, 456) == 0) return 11;

    WypnPaddedStruct ps = { 3, 10.0, 4, 1 };
    if (fabs(fn_struct_val(ps) - 15.0) > 1e-9) return 12;
    WypnNestedStruct ns;
    if (fn_struct_ptr(&ps, &ns) != 0 || fabs(ns.score - 30.0) > 1e-9) return 13;

    char cbuf[16];
    if (fn_cstr("Abc_xyz", cbuf, sizeof(cbuf)) != 7 || strcmp(cbuf, "ABC_XYZ") != 0) return 14;

    uint8_t src[4] = {1, 2, 3, 4}, dst[4] = {0};
    uint32_t chk = fn_xor(src, 4, 0xAA, dst);
    if (chk == 0 || dst[0] != (1 ^ 0xAA)) return 15;

    uint8_t* mem = fn_alloc(64, 0x5A);
    if (!mem || mem[0] != 0x5A || mem[63] != 0x5A || fn_audit() != 1) return 16;
    fn_free(mem);
    if (fn_audit() != 0) return 17;

    int64_t q = 0, r = 0; int32_t err = -1;
    if (fn_div(23, 5, &q, &r, &err) != 0 || q != 4 || r != 3 || err != 0) return 18;
    if (fn_div(23, 0, &q, &r, &err) != -1 || err != 1) return 19;

    WypnSortItem items[3] = {{30, 1, 1.0}, {10, 2, 2.0}, {20, 3, 3.0}};
    int asc = 1;
    if (fn_qsort(items, 3, test_cmp, &asc) != 0 || items[0].key != 10 || items[2].key != 30) return 20;

    int64_t vals[3] = {2, 3, 4};
    int64_t mul = 10;
    if (fn_fold(vals, 3, 5, test_fold_step, &mul) != 95) return 21;

    /* Verify double-free audit triggers non-zero, and reset clears it */
    uint8_t* m2 = fn_alloc(8, 1);
    fn_free(m2);
    fn_free(m2);
    if (fn_audit() == 0) return 22;
    fn_reset();
    if (fn_audit() != 0) return 23;

    CLOSE_LIB(lib);
    return 0;
}
`)
	driverBin, err := BuildCFixtureExec("ffi_driver", map[string][]byte{
		"wypn_ffi_fixture.h": fixtures.WypnFFIFixtureH,
		"ffi_driver.c":       driverSrc,
	})
	if err != nil {
		t.Fatalf("BuildCFixtureExec(ffi_driver): %v", err)
	}
	if runtime.GOOS == "linux" {
		_ = driverBin
	}
	cmd := exec.Command(driverBin, dllPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffi_driver failed against %s: %v\n%s", dllPath, err, string(out))
	}
}

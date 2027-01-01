package suites

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestStage6SuitesStructuralIntegrity(t *testing.T) {
	expected := map[int]struct {
		slug        string
		hostTier    string
		harnessMode string
		minGate1    int
		minGate2    int
	}{
		51: {"dns-wire", "L2+L4", "net-protocol", 4, 1},
		52: {"http1-server", "L4+L5", "net-protocol", 4, 1},
		53: {"http1-client", "L1+L4", "net-protocol", 4, 2},
		54: {"resp-server", "L3+L4+L5", "net-protocol", 5, 1},
		55: {"ws-server", "L4+L5", "net-protocol", 4, 1},
		56: {"l7-proxy", "L4+L5", "net-protocol", 4, 1},
		57: {"rudp-stream", "L4+L5", "net-protocol", 3, 1},
		58: {"noise-tunnel", "L2+L4", "net-protocol", 4, 1},
		59: {"mqtt-broker", "L3+L4+L5", "net-protocol", 4, 1},
		60: {"bittorrent-peer", "L1+L4+L5", "net-protocol", 4, 1},
	}

	for id, exp := range expected {
		s, ok := DefaultRegistry().Get(id)
		if !ok {
			t.Fatalf("Stage 6 suite #%d not registered", id)
		}
		if s.Slug != exp.slug {
			t.Fatalf("#%d: slug = %q, want %q", id, s.Slug, exp.slug)
		}
		if s.Stage != 6 {
			t.Fatalf("#%d: Stage = %d, want 6", id, s.Stage)
		}
		if s.HostTier != exp.hostTier {
			t.Fatalf("#%d: HostTier = %q, want %q", id, s.HostTier, exp.hostTier)
		}
		if s.HarnessMode != exp.harnessMode {
			t.Fatalf("#%d: HarnessMode = %q, want %q", id, s.HarnessMode, exp.harnessMode)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("#%d: DesignPressures is empty", id)
		}
		for _, dep := range s.Reuses {
			if dep >= id {
				t.Fatalf("#%d: DAG violation dep %d >= id %d", id, dep, id)
			}
		}

		gate1, gate2 := 0, 0
		seenNames := make(map[string]bool)
		for _, tc := range s.Cases() {
			if err := ValidateTestCase(id, tc); err != nil {
				t.Fatalf("#%d/%s: ValidateTestCase failed: %v", id, tc.Name, err)
			}
			if seenNames[tc.Name] {
				t.Fatalf("#%d: duplicate test case name %q", id, tc.Name)
			}
			seenNames[tc.Name] = true
			if tc.CustomRun == nil {
				t.Fatalf("#%d/%s: net-protocol Stage 6 test case must provide CustomRun", id, tc.Name)
			}
			if tc.Category == "stress" {
				gate2++
				if tc.Stress == nil || tc.MaxWorkingRSSBytes == 0 {
					t.Fatalf("#%d/%s: stress case missing StressSpec or MaxWorkingRSSBytes", id, tc.Name)
				}
				if tc.Stress.Scaling != nil && tc.Stress.Scaling.SmallCustomRun == nil {
					t.Fatalf("#%d/%s: ScalingSpec missing SmallCustomRun", id, tc.Name)
				}
			} else {
				gate1++
			}
		}
		if gate1 < exp.minGate1 || gate2 < exp.minGate2 {
			t.Fatalf("#%d: gate1=%d (want>=%d) gate2=%d (want>=%d)", id, gate1, exp.minGate1, gate2, exp.minGate2)
		}
	}
}

type stubNoReadyProc struct {
	termed bool
	killed bool
}

func (p *stubNoReadyProc) WaitReadyLine(prefix string, timeout time.Duration) (string, error) {
	return "", errors.New("EOF before READY")
}
func (p *stubNoReadyProc) Stdin() io.WriteCloser         { return nil }
func (p *stubNoReadyProc) StdoutBytes() []byte           { return nil }
func (p *stubNoReadyProc) StderrBytes() []byte           { return []byte("boom") }
func (p *stubNoReadyProc) SignalTerm() error             { p.termed = true; return nil }
func (p *stubNoReadyProc) Kill() error                   { p.killed = true; return nil }
func (p *stubNoReadyProc) Wait(time.Duration) SubprocessOutcome {
	return SubprocessOutcome{ExitCode: 1}
}

func TestStage6NegativeRejectionRegressions(t *testing.T) {
	// 1. READY line validation regressions
	for _, bad := range []string{"", "LISTEN 127.0.0.1:8080", "READY invalid", "READY 127.0.0.1:0", "READY 127.0.0.1:70000"} {
		if _, err := s6ParseReadyAddr(bad); err == nil {
			t.Fatalf("expected s6ParseReadyAddr(%q) to fail", bad)
		}
	}
	if addr, err := s6ParseReadyAddr("READY 127.0.0.1:54321\n"); err != nil || addr != "127.0.0.1:54321" {
		t.Fatalf("s6ParseReadyAddr valid failed: addr=%q err=%v", addr, err)
	}

	tmp := t.TempDir()
	baseCtx := func(runFn func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome) CustomRunContext {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		t.Cleanup(cancel)
		return CustomRunContext{
			Ctx:        c,
			BaseCmd:    []string{"stub-bin"},
			WorkDir:    tmp,
			Timeout:    3 * time.Second,
			Deadline:   time.Now().Add(3 * time.Second),
			RunProcess: runFn,
			StartManaged: func(ManagedProcSpec) (ManagedProc, error) {
				return &stubNoReadyProc{}, nil
			},
		}
	}

	// 2. CLI-driven suites (#51, #53, #58, #60) MUST reject bogus stdout / exit 0 when wrong
	if res := s51RunSmokeAAndAAAA(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`{"rcode":0,"rcode_name":"NOERROR","answers":[],"transport":"udp"}`)}
	})); res.Passed {
		t.Fatal("s51 smoke must reject empty answers")
	}

	if res := s53RunPoolReuse(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`[{"ok":true,"status":200}]`)}
	})); res.Passed {
		t.Fatal("s53 pool reuse must reject incomplete batch output")
	}

	if res := s58RunX25519AndLowOrder(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`{"shared":"0000","all_zero":false}`)}
	})); res.Passed {
		t.Fatal("s58 x25519 must reject mismatched shared secret")
	}

	if res := s60RunBencodeStrict(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`{"info_hash":"bad","length":0,"pieces":0}`)}
	})); res.Passed {
		t.Fatal("s60 bencode-hash must reject wrong info_hash")
	}

	// 3. Server-driven suites (#52, #54, #55, #56, #57, #59) must fail cleanly on READY failure without hanging
	for _, fn := range []struct {
		name string
		run  func(CustomRunContext) CustomRunResult
	}{
		{"s52", s52RunSmoke},
		{"s54", s54RunCoreCommands},
		{"s55", s55RunSmokeEchoAndFrag},
		{"s56", s56RunRoutingAndWeightedRR},
		{"s57", s57RunCleanEcho},
		{"s59", s59RunSmokeAndRetained},
	} {
		res := fn.run(baseCtx(nil))
		if res.Passed {
			t.Fatalf("%s must fail when server fails to emit READY", fn.name)
		}
	}
}

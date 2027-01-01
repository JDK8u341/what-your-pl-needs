package suites

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestStage7SuitesStructuralIntegrity(t *testing.T) {
	expected := map[int]struct {
		slug        string
		hostTier    string
		harnessMode string
		minGate1    int
		minGate2    int
	}{
		61: {"polite-crawler", "L3+L4+L5", "net-protocol", 4, 2},
		62: {"resil-gateway", "L2+L4+L5", "net-protocol", 5, 1},
		63: {"lease-jobq", "L2+L3+L4+L5", "net-protocol", 5, 1},
		64: {"commit-log", "L1+L3+L4+L5", "net-protocol", 5, 1},
		65: {"supervise-tree", "L3+L4+L5", "net-protocol", 5, 1},
		66: {"swim-gossip", "L2+L5", "multi-node-sim", 4, 1},
		67: {"delta-crdt", "L5", "multi-node-sim", 4, 1},
		68: {"raft-kv", "L1+L2+L3+L5", "multi-node-sim", 4, 1},
		69: {"mini-dynamo", "L3+L4+L5", "multi-node-sim", 5, 1},
		70: {"sharded-2pc", "L3+L4+L5", "multi-node-sim", 4, 1},
	}

	for id, exp := range expected {
		s, ok := DefaultRegistry().Get(id)
		if !ok {
			t.Fatalf("Stage 7 suite #%d not registered", id)
		}
		if s.Slug != exp.slug {
			t.Fatalf("#%d: slug = %q, want %q", id, s.Slug, exp.slug)
		}
		if s.Stage != 7 {
			t.Fatalf("#%d: Stage = %d, want 7", id, s.Stage)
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
				t.Fatalf("#%d/%s: Stage 7 test case must provide CustomRun", id, tc.Name)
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

type s7StubNoReadyProc struct{}

func (p *s7StubNoReadyProc) WaitReadyLine(prefix string, timeout time.Duration) (string, error) {
	return "", errors.New("EOF before READY")
}
func (p *s7StubNoReadyProc) Stdin() io.WriteCloser         { return nil }
func (p *s7StubNoReadyProc) StdoutBytes() []byte           { return nil }
func (p *s7StubNoReadyProc) StderrBytes() []byte           { return []byte("boom") }
func (p *s7StubNoReadyProc) SignalTerm() error             { return nil }
func (p *s7StubNoReadyProc) Kill() error                   { return nil }
func (p *s7StubNoReadyProc) Wait(time.Duration) SubprocessOutcome {
	return SubprocessOutcome{ExitCode: 1}
}

func TestStage7NegativeRejectionRegressions(t *testing.T) {
	// 1. READY parser must reject malformed/missing READY lines
	for _, bad := range []string{"", "LISTEN 127.0.0.1:8080", "READY invalid", "READY 127.0.0.1:0", "READY 127.0.0.1:70000"} {
		if _, err := s7ParseReadyAddr(bad); err == nil {
			t.Fatalf("expected s7ParseReadyAddr(%q) to fail", bad)
		}
	}
	if addr, err := s7ParseReadyAddr("READY 127.0.0.1:54321\n"); err != nil || addr != "127.0.0.1:54321" {
		t.Fatalf("s7ParseReadyAddr valid failed: addr=%q err=%v", addr, err)
	}

	// 2. Wing-Gong linearizability checker MUST reject stale-read violation
	badHist := []s7HistoryOp{
		{InvokeSeq: 1, ReturnSeq: 2, Type: "write", Key: "x", Value: 1, Outcome: s7OutcomeOK},
		{InvokeSeq: 3, ReturnSeq: 4, Type: "write", Key: "x", Value: 2, Outcome: s7OutcomeOK},
		{InvokeSeq: 5, ReturnSeq: 6, Type: "read", Key: "x", HasValue: true, Value: 1, Outcome: s7OutcomeOK},
	}
	if err := s7CheckLinearizability(badHist); err == nil {
		t.Fatal("s7CheckLinearizability must reject stale read x=1 after x=2 completed")
	}

	tmp := t.TempDir()
	baseCtx := func(runFn func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome) CustomRunContext {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		t.Cleanup(cancel)
		return CustomRunContext{
			Ctx:      c,
			BaseCmd:  []string{"stub-bin"},
			WorkDir:  tmp,
			Timeout:  3 * time.Second,
			Deadline: time.Now().Add(3 * time.Second),
			RunProcess: func(argv []string, workDir string, env map[string]string, stdin []byte, timeout time.Duration) SubprocessOutcome {
				if runFn == nil {
					return SubprocessOutcome{ExitCode: 1}
				}
				return runFn(argv, workDir, env, stdin, timeout)
			},
			StartManaged: func(ManagedProcSpec) (ManagedProc, error) {
				return &s7StubNoReadyProc{}, nil
			},
		}
	}

	// 3. CLI suites (#61, #67) must reject false/empty stdout even on exit 0
	if res := s61RunBasicGraphAndRobots(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`{"pages":[]}`)}
	})); res.Passed {
		t.Fatal("s61 smoke must reject empty pages output")
	}
	if res := s67RunSmokeEvalLaws(baseCtx(func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{ExitCode: 0, Stdout: []byte(`{"ok":false}`)}
	})); res.Passed {
		t.Fatal("s67 eval must reject ok=false output")
	}

	// 4. Server/node suites (#62..#66, #68..#70) must fail cleanly when processes fail READY/init
	for _, fn := range []struct {
		name string
		run  func(CustomRunContext) CustomRunResult
	}{
		{"s62", s62RunTokenBucketVirtualClock},
		{"s63", s63RunSmokeLifecycle},
		{"s64", s64RunSmoke},
		{"s65", s65RunSmokeOneForOne},
		{"s66", s66RunSmokeBroadcast},
		{"s68", s68RunSmokeElectionFailover},
		{"s69", s69RunSmokeQuorum},
		{"s70", s70RunSmokeAtomic},
	} {
		res := fn.run(baseCtx(nil))
		if res.Passed {
			t.Fatalf("%s must fail when managed process fails readiness", fn.name)
		}
	}
}

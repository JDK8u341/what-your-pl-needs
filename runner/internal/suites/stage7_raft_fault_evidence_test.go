package suites

import (
	"errors"
	"testing"
	"time"
)

func s68CompleteEvidence(total int) s68StressEvidence {
	e := s68StressEvidence{partitionLeader: "n0", partitionDrops: 7, minorityRejected: true, healed: true, killed: "n2", killedExit: -1, killedVerified: true, deadUnreachable: true, restarted: "n2", restartCount: 1, recoveryDrops: 6, recoveryQuorum: []string{"n2", "n3", "n4"}, finalHealed: true}
	for i, n := range []string{"warm", "partition", "leader-down", "recovered"} {
		e.addPhase(n, total*i/4, total*(i+1)/4, total/4)
	}
	return e
}
func TestRaftStressRequiresFaultProgressEvidence(t *testing.T) {
	for _, total := range []int{80, 800} {
		if err := s68CompleteEvidence(total).validate(total); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			name    string
			corrupt func(*s68StressEvidence)
		}{
			{"fast-workload-skipped-nemesis", func(e *s68StressEvidence) { e.phases = e.phases[:1] }},
			{"no-dropped-traffic", func(e *s68StressEvidence) { e.partitionDrops = 0 }},
			{"minority-accepted-write", func(e *s68StressEvidence) { e.minorityRejected = false }},
			{"partition-no-definite-work", func(e *s68StressEvidence) { e.phases[1].definite = 0 }},
			{"not-healed", func(e *s68StressEvidence) { e.healed = false }},
			{"no-actual-crash", func(e *s68StressEvidence) { e.killedVerified = false }},
			{"clean-exit-not-crash", func(e *s68StressEvidence) { e.killedExit = 0 }},
			{"crash-only-after-work", func(e *s68StressEvidence) { e.phases[2].to = e.phases[2].from }},
			{"killed-node-still-reachable", func(e *s68StressEvidence) { e.deadUnreachable = false }},
			{"restarts-wrong-node", func(e *s68StressEvidence) { e.restarted = "n0" }},
			{"no-restart", func(e *s68StressEvidence) { e.restartCount = 0 }},
			{"restart-outside-quorum", func(e *s68StressEvidence) { e.recoveryQuorum = []string{"n0", "n1", "n3"} }},
			{"no-recovery-partition-drops", func(e *s68StressEvidence) { e.recoveryDrops = 0 }},
			{"missing-final-heal", func(e *s68StressEvidence) { e.finalHealed = false }},
		} {
			t.Run(test.name, func(t *testing.T) {
				e := s68CompleteEvidence(total)
				test.corrupt(&e)
				if err := e.validate(total); err == nil {
					t.Fatalf("invalid evidence passed: %s", e.String())
				}
			})
		}
	}
}

// The router evidence counts only actual inter-node partition crossings,
// not generic drops (e.g. nonexistent clients) or the SetPartitions call.
func TestRaftStressPartitionDropReceipt(t *testing.T) {
	cl := &s7Cluster{
		nodes: map[string]*s7SimNode{"n0": {alive: true}, "n1": {alive: true}, "n2": {alive: true}},
	}
	cl.SetPartitions([][]string{{"n0", "n1"}, {"n2"}})
	if got := cl.Stats().PartitionMessagesDropped; got != 0 {
		t.Fatalf("setting partition fabricated a drop: %d", got)
	}
	cl.routeMessage(s7MaelstromMsg{Src: "n0", Dest: "n1"})
	cl.routeMessage(s7MaelstromMsg{Src: "n0", Dest: "client"})
	if got := cl.Stats().PartitionMessagesDropped; got != 0 {
		t.Fatalf("non-crossing traffic counted: %d", got)
	}
	cl.routeMessage(s7MaelstromMsg{Src: "n0", Dest: "n2"})
	if got := cl.Stats().PartitionMessagesDropped; got != 1 {
		t.Fatalf("actual crossing not counted: %d", got)
	}
	cl.SetPartitions(nil)
	cl.routeMessage(s7MaelstromMsg{Src: "n0", Dest: "n2"})
	if got := cl.Stats().PartitionMessagesDropped; got != 1 {
		t.Fatalf("healed link still treated as partitioned: %d", got)
	}
}

type s68CrashReceiptStub struct {
	s7StubNoReadyProc
	out    SubprocessOutcome
	err    error
	killed bool
}

func (p *s68CrashReceiptStub) Kill() error                          { p.killed = true; return p.err }
func (p *s68CrashReceiptStub) Wait(time.Duration) SubprocessOutcome { return p.out }

func TestRaftStressCrashRequiresTerminatedLiveProcess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    SubprocessOutcome
		err    error
		alive  bool
		wantOK bool
	}{
		{"abnormal-exit", SubprocessOutcome{ExitCode: -1}, nil, true, true},
		{"already-dead", SubprocessOutcome{ExitCode: -1}, nil, false, false},
		{"graceful-exit", SubprocessOutcome{ExitCode: 0}, nil, true, false},
		{"kill-failed", SubprocessOutcome{ExitCode: -1}, errors.New("kill failed"), true, false},
		{"wait-timeout", SubprocessOutcome{ExitCode: -1, TimedOut: true}, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &s68CrashReceiptStub{out: tc.out, err: tc.err}
			cl := &s7Cluster{nodes: map[string]*s7SimNode{"n0": {alive: tc.alive, proc: p}}}
			_, err := cl.CrashNode("n0")
			if (err == nil) != tc.wantOK || p.killed != tc.alive {
				t.Fatalf("receipt accepted=%v killed=%v err=%v", err == nil, p.killed, err)
			}
		})
	}
}

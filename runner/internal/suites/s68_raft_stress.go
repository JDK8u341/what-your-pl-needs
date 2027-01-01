package suites

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Progress is measured in completed client operations, not wall-clock
// sleeps. Even the smaller 80-op run must execute every fault phase.
const s68StressWorkers = 4

type s68StressPhase struct {
	name               string
	from, to, definite int
}

type s68StressEvidence struct {
	phases           []s68StressPhase
	partitionLeader  string
	partitionDrops   uint64
	minorityRejected bool
	healed           bool
	killed           string
	killedExit       int
	killedVerified   bool
	deadUnreachable  bool
	restarted        string
	restartCount     int
	recoveryDrops    uint64
	recoveryQuorum   []string
	finalHealed      bool
}

func (e *s68StressEvidence) addPhase(name string, from, to, definite int) {
	e.phases = append(e.phases, s68StressPhase{name, from, to, definite})
}

func (e s68StressEvidence) validate(total int) error {
	names := []string{"warm", "partition", "leader-down", "recovered"}
	if len(e.phases) != len(names) {
		return fmt.Errorf("fault schedule incomplete: %v", e.phases)
	}
	for i, p := range e.phases {
		if p.name != names[i] || p.from != total*i/4 || p.to != total*(i+1)/4 || p.definite <= 0 || p.definite > p.to-p.from {
			return fmt.Errorf("fault phase %s did not overlap completed, definite client work: %+v", names[i], p)
		}
	}
	if e.partitionLeader == "" || e.partitionDrops == 0 || !e.minorityRejected || !e.healed {
		return fmt.Errorf("partition, minority rejection, or heal not confirmed")
	}
	if e.killed == "" || !e.killedVerified || e.killedExit == 0 || !e.deadUnreachable || e.restarted != e.killed || e.restartCount != 1 {
		return fmt.Errorf("live leader crash and same-node restart not confirmed")
	}
	member := false
	for _, n := range e.recoveryQuorum {
		member = member || n == e.restarted
	}
	if !member || len(e.recoveryQuorum) != 3 || e.recoveryDrops == 0 || !e.finalHealed {
		return fmt.Errorf("restarted node did not participate in a recovered majority")
	}
	return nil
}

func (e s68StressEvidence) String() string {
	var phases []string
	for _, p := range e.phases {
		phases = append(phases, fmt.Sprintf("%s=%d..%d(%d definite)", p.name, p.from, p.to, p.definite))
	}
	return fmt.Sprintf("phases=[%s]; partition leader=%s drops=%d minority_rejected=%v healed=%v; killed=%s exit=%d verified=%v unreachable=%v; restarted=%s count=%d recovery_quorum=%v drops=%d healed=%v",
		strings.Join(phases, ", "), e.partitionLeader, e.partitionDrops, e.minorityRejected, e.healed, e.killed, e.killedExit, e.killedVerified, e.deadUnreachable, e.restarted, e.restartCount, e.recoveryQuorum, e.recoveryDrops, e.finalHealed)
}

func s68OtherNodes(all []string, skip ...string) []string {
	var out []string
	for _, n := range all {
		found := false
		for _, excluded := range skip {
			found = found || n == excluded
		}
		if !found {
			out = append(out, n)
		}
	}
	return out
}

// Probe one acknowledged, private key outside the 80/800 workload. Retrying
// the same idempotent write is safe; an acknowledged wrong read is not retried.
const s68StressMarker = "stress-durable-marker"

func s68Checkpoint(cl *s7Cluster, nodes []string, value int64, write bool) (string, error) {
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		leader, _, err := s68FindLeader(cl, nodes, min(time.Until(deadline), 5*time.Second))
		if err != nil {
			return "", err
		}
		body := map[string]any{"type": "read", "key": s68StressMarker}
		if write {
			body["type"], body["value"] = "write", value
		}
		rep, err := cl.SendClientRPC("stress-probe", leader, body, min(time.Until(deadline), 2*time.Second))
		if err == nil {
			if write && rep.Body["type"] == "write_ok" {
				return leader, nil
			}
			if !write {
				v, ok := s7ToInt64(rep.Body["value"])
				if rep.Body["type"] == "read_ok" {
					if ok && v == value {
						return leader, nil
					}
					return "", fmt.Errorf("durable marker=%v, want %d after fault", rep.Body, value)
				}
				code, _ := s7ToInt64(rep.Body["code"])
				if rep.Body["type"] != "error" || code != 11 {
					return "", fmt.Errorf("durable marker unavailable/invalid: %v", rep.Body)
				}
			}
		}
		if cl.ctx.Ctx != nil && cl.ctx.Ctx.Err() != nil {
			return "", cl.ctx.Ctx.Err()
		}
	}
	return "", fmt.Errorf("durable marker %d not acknowledged by %v", value, nodes)
}

type s68StressHistory struct {
	seq   atomic.Int64
	okOps atomic.Int64
	mu    sync.Mutex
	ops   []s7HistoryOp
}

func (h *s68StressHistory) runPhase(ctx CustomRunContext, cl *s7Cluster, leader string, nodes []string, totalOps, phase int) s68StressPhase {
	// Preserve the original key selection, per-client operations and outcome
	// semantics. No failed write/CAS is resubmitted under a different ID.
	tracker := s68LeaderTracker{node: leader, discover: func() (string, error) {
		timer := time.NewTimer(60 * time.Millisecond)
		defer timer.Stop()
		var done <-chan struct{}
		if ctx.Ctx != nil {
			done = ctx.Ctx.Done()
		}
		select {
		case <-done:
			return "", ctx.Ctx.Err()
		case <-timer.C:
		}
		node, _, err := s68FindLeader(cl, nodes, 5*time.Second)
		return node, err
	}}
	perW := totalOps / s68StressWorkers
	begin, end := perW*phase/4, perW*(phase+1)/4
	from := len(h.ops)
	before := h.okOps.Load()
	var wg sync.WaitGroup
	for w := 0; w < s68StressWorkers; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			cid := fmt.Sprintf("c%d", wid)
			for i := begin; i < end; i++ {
				if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
					return
				}
				key := fmt.Sprintf("k%d", (wid*perW+i)%16)
				target, epoch := tracker.target()
				if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
					return
				}
				op := s7HistoryOp{InvokeSeq: h.seq.Add(1), Key: key, ClientID: cid}
				switch i % 3 {
				case 0:
					val := int64((i % 5) + 1)
					op.Type, op.Value = "write", val
					rep, err := cl.SendClientRPC(cid, target, map[string]any{"type": "write", "key": key, "value": val}, 2*time.Second)
					op.ReturnSeq = h.seq.Add(1)
					if err == nil && rep.Body["type"] == "write_ok" {
						op.Outcome = s7OutcomeOK
						h.okOps.Add(1)
					} else {
						op.Outcome = s7OutcomeInfo
					}
				case 1:
					oldV, newV := int64((i%5)+1), int64(((i+1)%5)+1)
					op.Type, op.OldValue, op.NewValue = "cas", oldV, newV
					rep, err := cl.SendClientRPC(cid, target, map[string]any{"type": "cas", "key": key, "from": oldV, "to": newV}, 2*time.Second)
					op.ReturnSeq = h.seq.Add(1)
					op.Outcome = s7OutcomeInfo
					if err == nil && rep.Body["type"] == "cas_ok" {
						op.Outcome = s7OutcomeOK
						h.okOps.Add(1)
					} else if err == nil && rep.Body["type"] == "error" {
						code, _ := s7ToInt64(rep.Body["code"])
						if code == 20 || code == 22 {
							op.Outcome = s7OutcomeFail
							h.okOps.Add(1)
						}
					}
				case 2:
					op.Type = "read"
					rep, err := cl.SendClientRPC(cid, target, map[string]any{"type": "read", "key": key}, 2*time.Second)
					op.ReturnSeq = h.seq.Add(1)
					op.Outcome = s7OutcomeInfo
					if err == nil && rep.Body["type"] == "read_ok" {
						v, _ := s7ToInt64(rep.Body["value"])
						op.Outcome, op.HasValue, op.Value = s7OutcomeOK, true, v
						h.okOps.Add(1)
					} else if err == nil && rep.Body["type"] == "error" {
						code, _ := s7ToInt64(rep.Body["code"])
						if code == 20 {
							op.Outcome = s7OutcomeOK
							h.okOps.Add(1)
						}
					}
				}
				h.mu.Lock()
				h.ops = append(h.ops, op)
				h.mu.Unlock()
				tracker.after(epoch, op.Outcome)
			}
		}(w)
	}
	wg.Wait()
	return s68StressPhase{from: from, to: len(h.ops), definite: int(h.okOps.Load() - before)}
}

func s68MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		cl, err := s7NewCluster(ctx, 5, 6868, func(_, nodeDir string) []string {
			return []string{"--data-dir", nodeDir, "--snapshot-threshold", "100", "--election-min-ms", "120", "--election-max-ms", "220", "--heartbeat-ms", "40"}
		}, s7NemesisCfg{})
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer cl.Close()
		if err := cl.Start(); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		all := []string{"n0", "n1", "n2", "n3", "n4"}
		var trace s68StressEvidence
		var h s68StressHistory
		fail := func(err error) CustomRunResult {
			cl.MarkWorkloadEnd()
			_ = cl.Close()
			st := cl.Stats()
			return CustomRunResult{Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("%v; %s", err, trace.String())}
		}
		phase := func(i int, name, leader string, nodes []string) error {
			p := h.runPhase(ctx, cl, leader, nodes, totalOps, i)
			trace.addPhase(name, p.from, p.to, p.definite)
			if p.to != totalOps*(i+1)/4 || p.definite <= 0 {
				return fmt.Errorf("%s workload incomplete or no definite result: %+v", name, p)
			}
			return nil
		}
		if totalOps%16 != 0 {
			return fail(fmt.Errorf("workload must split into 4 clients and 4 phases: %d", totalOps))
		}
		leader, err := s68Checkpoint(cl, all, 1, true)
		if err != nil {
			return fail(err)
		}
		cl.MarkWorkloadStart()
		if err = phase(0, "warm", leader, all); err != nil {
			return fail(err)
		}

		// Use the leader we actually observe, rather than a guessed node.
		leader, err = s68Checkpoint(cl, all, 1, false)
		if err != nil {
			return fail(err)
		}
		trace.partitionLeader = leader
		others := s68OtherNodes(all, leader)
		minority := []string{leader, others[0]}
		majority := others[1:]
		beforeDrop := cl.Stats().PartitionMessagesDropped
		cl.SetPartitions([][]string{minority, majority})
		nextLeader, err := s68Checkpoint(cl, majority, 1, false)
		if err != nil {
			return fail(err)
		}
		// Attempt a real isolated-leader write while the majority's workload
		// progresses. The probe is distinct from the fixed-size history.
		type probeResult struct {
			rep s7MaelstromMsg
			err error
		}
		probe := make(chan probeResult, 1)
		go func() {
			rep, err := cl.SendClientRPC("minority-probe", leader, map[string]any{"type": "write", "key": s68StressMarker, "value": int64(-1)}, 1200*time.Millisecond)
			probe <- probeResult{rep, err}
		}()
		phaseErr := phase(1, "partition", nextLeader, majority)
		minorityResult := <-probe
		if phaseErr != nil {
			return fail(phaseErr)
		}
		// A timeout or normal temporary-unavailable reply is an expected
		// observable failure in the isolated minority.
		code, _ := s7ToInt64(minorityResult.rep.Body["code"])
		trace.minorityRejected = minorityResult.err != nil || (minorityResult.rep.Body["type"] == "error" && code == 11)
		if !trace.minorityRejected {
			return fail(fmt.Errorf("isolated leader answered write: %v", minorityResult.rep))
		}
		if _, err = s68Checkpoint(cl, majority, 2, true); err != nil {
			return fail(err)
		}
		trace.partitionDrops = cl.Stats().PartitionMessagesDropped - beforeDrop
		if trace.partitionDrops == 0 {
			return fail(fmt.Errorf("partition dropped no inter-node traffic"))
		}
		cl.SetPartitions(nil)
		trace.healed = true

		// Kill the current leader, preserve that exact node's data directory,
		// and leave it dead until a whole concurrent workload phase finishes.
		victim, err := s68Checkpoint(cl, all, 2, false)
		if err != nil {
			return fail(err)
		}
		trace.killed = victim
		killed, err := cl.CrashNode(victim)
		trace.killedExit = killed.ExitCode
		if err != nil {
			return fail(err)
		}
		trace.killedVerified = true
		_, err = cl.SendClientRPC("dead-probe", victim, map[string]any{"type": "read", "key": s68StressMarker}, 500*time.Millisecond)
		trace.deadUnreachable = err != nil
		if !trace.deadUnreachable {
			return fail(fmt.Errorf("killed leader still answered a read"))
		}
		survivors := s68OtherNodes(all, victim)
		leader, err = s68Checkpoint(cl, survivors, 2, false)
		if err != nil {
			return fail(err)
		}
		if err = phase(2, "leader-down", leader, survivors); err != nil {
			return fail(err)
		}
		if _, err = s68Checkpoint(cl, survivors, 3, true); err != nil {
			return fail(err)
		}

		beforeRestart := cl.Stats().InvocationCount
		if err = cl.RestartNode(victim); err != nil {
			return fail(err)
		}
		trace.restarted = victim
		trace.restartCount = cl.Stats().InvocationCount - beforeRestart
		leader, err = s68Checkpoint(cl, all, 3, false)
		if err != nil {
			return fail(err)
		}
		// A successful init alone need not mean a node can rejoin a quorum.
		// Require an observable majority of three that includes the restarted
		// process; no state/log-format assertions are needed.
		quorum := []string{victim}
		for _, n := range append([]string{leader}, survivors...) {
			if len(quorum) == 3 {
				break
			}
			if len(s68OtherNodes([]string{n}, quorum...)) != 0 {
				quorum = append(quorum, n)
			}
		}
		trace.recoveryQuorum = quorum
		beforeDrop = cl.Stats().PartitionMessagesDropped
		cl.SetPartitions([][]string{quorum, s68OtherNodes(all, quorum...)})
		leader, err = s68Checkpoint(cl, quorum, 3, false)
		if err != nil {
			return fail(err)
		}
		if err = phase(3, "recovered", leader, quorum); err != nil {
			return fail(err)
		}
		if _, err = s68Checkpoint(cl, quorum, 4, true); err != nil {
			return fail(err)
		}
		trace.recoveryDrops = cl.Stats().PartitionMessagesDropped - beforeDrop
		cl.SetPartitions(nil)
		trace.finalHealed = true
		if leader, err = s68Checkpoint(cl, all, 4, false); err != nil {
			return fail(err)
		}

		// This is the same externally reported WAL metric as the compaction
		// conformance test; allow twice its 50-entry cap at threshold 100.
		status, statusErr := cl.SendClientRPC("wal-audit", leader, map[string]any{"type": "raft_status"}, 2*time.Second)
		walBytes, walOK := s7ToInt64(status.Body["wal_bytes"])
		if statusErr != nil || !walOK || walBytes < 0 || walBytes > 128*1024 {
			return fail(fmt.Errorf("leader WAL bytes=%d valid=%v (limit 128 KiB): %v", walBytes, walOK, statusErr))
		}
		cl.MarkWorkloadEnd()
		_ = cl.Close()
		st := cl.Stats()
		if err = trace.validate(totalOps); err != nil {
			return fail(err)
		}
		if len(h.ops) != totalOps {
			return fail(fmt.Errorf("history length=%d want=%d", len(h.ops), totalOps))
		}
		if err = s7CheckLinearizability(h.ops); err != nil {
			return fail(err)
		}
		if h.okOps.Load() < int64(totalOps/4) {
			return fail(fmt.Errorf("too few successful ops: %d/%d", h.okOps.Load(), totalOps))
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("5-node %d ops (%d definite) Wing-Gong linearizable; WAL=%dB; %s", len(h.ops), h.okOps.Load(), walBytes, trace.String())}
	}
}

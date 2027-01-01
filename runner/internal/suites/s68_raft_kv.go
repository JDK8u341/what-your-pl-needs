package suites

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func s68RaftKV() ChallengeSuite {
	return ChallengeSuite{
		ID:              68,
		Slug:            "raft-kv",
		Title:           "Raft Consensus Replicated KV Store with Snapshots",
		Stage:           7,
		HostTier:        "L1+L2+L3+L5",
		HarnessMode:     "multi-node-sim",
		DesignPressures: []string{"DP-10", "DP-11"},
		Reuses:          []int{20, 22, 24, 27, 47},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "leader_election_and_linearizable_failover",
					Category:    "smoke",
					Description: "Elect leader on 3-node Raft cluster, write/read key, kill leader, re-elect and preserve linearizable state",
					Timeout:     18 * time.Second,
					CustomRun:   s68RunSmokeElectionFailover,
				},
				{
					Name:        "figure8_commit_safety_and_persisted_vote_sigkill",
					Category:    "conformance",
					Description: "Minority partition rejects writes, leader steps down, SIGKILL + restart preserves WAL & durable vote/term",
					Timeout:     20 * time.Second,
					CustomRun:   s68RunFigure8AndPersistedVote,
				},
				{
					Name:        "snapshot_compaction_and_install_snapshot_catchup",
					Category:    "conformance",
					Description: "600 writes trigger snapshots keeping WAL bounded, killed lagging node restarts and catches up via InstallSnapshot",
					Timeout:     30 * time.Second,
					CustomRun:   s68RunSnapshotCatchup,
				},
				{
					Name:        "adversarial_stale_term_and_cas_mismatch",
					Category:    "adversarial",
					Description: "Verify CAS precondition error 22, missing key error 20, follower error 11, and stale term RPC rejection",
					Timeout:     18 * time.Second,
					CustomRun:   s68RunAdversarial,
				},
				{
					Name:               "stress_5node_partition_linearizability",
					Category:           "stress",
					Description:        "5-node Raft N=80 vs 10N=800 concurrent reads/writes/CAS under partitions & leader kills checked with Wing-Gong CheckLinearizability",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s68MakeStressRun(80),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s68MakeStressRun(800),
				},
			}
		},
	}
}

func s68FindLeader(cl *s7Cluster, nodes []string, timeout time.Duration) (string, int64, error) {
	deadline := time.Now().Add(timeout)
	call := func(n, typ string) (s7MaelstromMsg, error) {
		if cl.ctx.Ctx != nil && cl.ctx.Ctx.Err() != nil {
			return s7MaelstromMsg{}, cl.ctx.Ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return s7MaelstromMsg{}, context.DeadlineExceeded
		}
		return cl.SendClientRPC("c1", n, map[string]any{"type": typ}, min(remaining, 500*time.Millisecond))
	}
	for time.Now().Before(deadline) && (cl.ctx.Ctx == nil || cl.ctx.Ctx.Err() == nil) {
		var bestLeader string
		var bestTerm int64
		for _, n := range nodes {
			rep, err := call(n, "raft_status")
			if err != nil {
				continue
			}
			role := fmt.Sprint(rep.Body["role"])
			term, _ := s7ToInt64(rep.Body["term"])
			if role == "leader" && term >= bestTerm {
				bestLeader = n
				bestTerm = term
			}
		}
		if bestLeader != "" {
			return bestLeader, bestTerm, nil
		}
		time.Sleep(60 * time.Millisecond)
	}
	return "", 0, fmt.Errorf("no Raft leader elected within %v", timeout)
}

func s68RunSmokeElectionFailover(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 3, 68, func(_, nodeDir string) []string {
		return []string{"--data-dir", nodeDir, "--election-min-ms", "120", "--election-max-ms", "220", "--heartbeat-ms", "40"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	nodes := []string{"n0", "n1", "n2"}
	leader, _, err := s68FindLeader(cl, nodes, 5*time.Second)
	if err != nil {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	wr, err := cl.SendClientRPC("c1", leader, map[string]any{"type": "write", "key": "k1", "value": int64(42)}, 3*time.Second)
	if err != nil || wr.Body["type"] != "write_ok" {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("write failed: %v err=%v", wr, err)}
	}

	// Kill leader -> remaining 2 nodes elect new leader cleanly
	_ = cl.KillNode(leader)
	var survivors []string
	for _, n := range nodes {
		if n != leader {
			survivors = append(survivors, n)
		}
	}
	newLeader, _, err := s68FindLeader(cl, survivors, 5*time.Second)
	if err != nil {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("failover election failed: %v", err)}
	}
	rd, err := cl.SendClientRPC("c1", newLeader, map[string]any{"type": "read", "key": "k1"}, 3*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	val, _ := s7ToInt64(rd.Body["value"])
	if err != nil || rd.Body["type"] != "read_ok" || val != 42 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("post-failover read=%v err=%v", rd, err)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "3-node Raft election + leader kill failover OK"}
}

func s68RunFigure8AndPersistedVote(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 5, 168, func(_, nodeDir string) []string {
		return []string{"--data-dir", nodeDir, "--election-min-ms", "120", "--election-max-ms", "240", "--heartbeat-ms", "40"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	all := []string{"n0", "n1", "n2", "n3", "n4"}
	l1, term1, err := s68FindLeader(cl, all, 5*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, _ = cl.SendClientRPC("c1", l1, map[string]any{"type": "write", "key": "base", "value": int64(1)}, 3*time.Second)

	// Isolate old leader l1 in minority {l1, peer}; majority has 3 nodes -> must elect new leader
	var minority, majority []string
	minority = append(minority, l1)
	for _, n := range all {
		if n == l1 {
			continue
		}
		if len(minority) < 2 {
			minority = append(minority, n)
		} else {
			majority = append(majority, n)
		}
	}
	cl.SetPartitions([][]string{minority, majority})

	// Minority write to isolated l1 must NOT succeed with write_ok
	minWr, minErr := cl.SendClientRPC("c1", l1, map[string]any{"type": "write", "key": "base", "value": int64(999)}, 1200*time.Millisecond)
	if minErr == nil && minWr.Body["type"] == "write_ok" {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "minority isolated leader committed write_ok!"}
	}

	l2, term2, err := s68FindLeader(cl, majority, 5*time.Second)
	if err != nil || term2 <= term1 {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("majority leader err=%v term2=%d term1=%d", err, term2, term1)}
	}
	_, _ = cl.SendClientRPC("c1", l2, map[string]any{"type": "write", "key": "base", "value": int64(2)}, 3*time.Second)

	// Heal partition & SIGKILL+Restart a follower to verify persisted term/votedFor & WAL durability
	cl.SetPartitions([][]string{all})
	victim := majority[len(majority)-1]
	if victim == l2 {
		victim = majority[0]
	}
	_ = cl.KillNode(victim)
	if err := cl.RestartNode(victim); err != nil {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("restart %s failed: %v", victim, err)}
	}
	// Let restarted node sync & check term >= term2
	var vTerm int64
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = cl.SendClientRPC("c1", l2, map[string]any{"type": "tick"}, 500*time.Millisecond)
		sr, err := cl.SendClientRPC("c1", victim, map[string]any{"type": "raft_status"}, 500*time.Millisecond)
		if err == nil {
			t, _ := s7ToInt64(sr.Body["term"])
			if t >= term2 {
				vTerm = t
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	curL, _, err := s68FindLeader(cl, all, 5*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	rd, err := cl.SendClientRPC("c1", curL, map[string]any{"type": "read", "key": "base"}, 3*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	val, _ := s7ToInt64(rd.Body["value"])
	if err != nil || vTerm < term2 || val != 2 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("vTerm=%d term2=%d val=%d err=%v", vTerm, term2, val, err)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "Figure-8 safety & persisted WAL/term recovery OK"}
}

func s68RunSnapshotCatchup(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 5, 268, func(_, nodeDir string) []string {
		return []string{
			"--data-dir", nodeDir,
			"--snapshot-threshold", "50",
			"--snapshot-chunk-bytes", "512",
			"--election-min-ms", "120",
			"--election-max-ms", "220",
			"--heartbeat-ms", "40",
		}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	all := []string{"n0", "n1", "n2", "n3", "n4"}
	leader, _, err := s68FindLeader(cl, all, 5*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	// Kill a follower ("n4" or if n4 is leader, pick "n3")
	lagger := "n4"
	if leader == lagger {
		lagger = "n3"
	}
	_ = cl.KillNode(lagger)

	var survivors []string
	for _, n := range all {
		if n != lagger {
			survivors = append(survivors, n)
		}
	}

	// Perform the documented 600 writes so snapshot compacts multiple times (threshold=50)
	for i := 0; i < 600; i++ {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			break
		}
		_, err := cl.SendClientRPC("c1", leader, map[string]any{"type": "write", "key": fmt.Sprintf("k%d", i%10), "value": int64(i)}, 2*time.Second)
		if err != nil {
			leader, _, _ = s68FindLeader(cl, survivors, 4*time.Second)
			_, err = cl.SendClientRPC("c1", leader, map[string]any{"type": "write", "key": fmt.Sprintf("k%d", i%10), "value": int64(i)}, 2*time.Second)
			if err != nil {
				st := cl.Stats()
				return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("write %d err=%v", i, err)}
			}
		}
	}

	// Check leader compacted snapshot & bounded WAL
	ls, statusErr := cl.SendClientRPC("c1", leader, map[string]any{"type": "raft_status"}, 2*time.Second)
	snapIdx, _ := s7ToInt64(ls.Body["last_included_index"])
	walBytes, walOK := s7ToInt64(ls.Body["wal_bytes"])
	if statusErr != nil || !walOK || walBytes < 0 || snapIdx < 200 || walBytes > 64*1024 {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("compaction failed snapIdx=%d walBytes=%d", snapIdx, walBytes)}
	}

	// Restart lagger -> must catch up via InstallSnapshot
	if err := cl.RestartNode(lagger); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	var lagSnap int64
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, nid := range survivors {
			_, _ = cl.SendClientRPC("c1", nid, map[string]any{"type": "tick"}, 500*time.Millisecond)
		}
		stMsg, err := cl.SendClientRPC("c1", lagger, map[string]any{"type": "raft_status"}, 500*time.Millisecond)
		if err == nil {
			li, _ := s7ToInt64(stMsg.Body["last_included_index"])
			la, _ := s7ToInt64(stMsg.Body["last_applied"])
			if li > 0 && la >= 599 {
				lagSnap = li
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	_ = cl.Close()
	st := cl.Stats()
	if lagSnap == 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("%s did not receive InstallSnapshot within 8s", lagger)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("600 writes compacted (snapIdx=%d wal=%dB) & InstallSnapshot caught up %s (snapIdx=%d)", snapIdx, walBytes, lagger, lagSnap)}
}

func s68RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 3, 368, func(_, nodeDir string) []string {
		return []string{"--data-dir", nodeDir, "--election-min-ms", "120", "--election-max-ms", "220", "--heartbeat-ms", "40"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	nodes := []string{"n0", "n1", "n2"}
	leader, term, err := s68FindLeader(cl, nodes, 5*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	follower := "n0"
	if leader == "n0" {
		follower = "n1"
	}

	// Missing key CAS -> error 20; follower write -> error 11; wrong from CAS -> error 22; stale term RV -> vote_granted=false
	rMiss, _ := cl.SendClientRPC("c1", leader, map[string]any{"type": "cas", "key": "nope", "from": int64(1), "to": int64(2)}, 2*time.Second)
	missCode, _ := s7ToInt64(rMiss.Body["code"])
	rFoll, _ := cl.SendClientRPC("c1", follower, map[string]any{"type": "write", "key": "x", "value": int64(1)}, 2*time.Second)
	follCode, _ := s7ToInt64(rFoll.Body["code"])
	if rFoll.Body["type"] == "write_ok" {
		rep, e := cl.SendClientRPC("c1", leader, map[string]any{"type": "read", "key": "x"}, 2*time.Second)
		v, ok := s7ToInt64(rep.Body["value"])
		if e != nil || rep.Body["type"] != "read_ok" || !ok || v != 1 {
			return CustomRunResult{Message: fmt.Sprintf("forwarded follower write not visible: %v err=%v", rep.Body, e)}
		}
	}
	_, _ = cl.SendClientRPC("c1", leader, map[string]any{"type": "write", "key": "x", "value": int64(10)}, 2*time.Second)
	rCasFail, _ := cl.SendClientRPC("c1", leader, map[string]any{"type": "cas", "key": "x", "from": int64(99), "to": int64(20)}, 2*time.Second)
	casCode, _ := s7ToInt64(rCasFail.Body["code"])

	// Stop an actual follower and inject one stale-term vote RPC bearing its
	// real identity. A vote response is peer traffic, not a client RPC.
	if _, e := cl.CrashNode(follower); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	staleRV, staleErr := cl.ProbePeerRPC(follower, leader, "request_vote_resp", map[string]any{"type": "request_vote", "term": term - 1, "candidate_id": follower, "last_log_index": int64(0), "last_log_term": int64(0)}, 2*time.Second)
	vote, valid := staleRV.Body["vote_granted"].(bool)
	replyTerm, validTerm := s7ToInt64(staleRV.Body["term"])
	if staleErr != nil || !valid || vote || !validTerm || replyTerm < term {
		return CustomRunResult{Message: fmt.Sprintf("stale-term peer vote was not explicitly denied: %v err=%v", staleRV.Body, staleErr)}
	}
	// The #47 public WAL record format has .wal segments. When the chosen
	// implementation exposes that format, inject a genuinely torn record
	// into the inactive follower and check it can rejoin. Do not assume a
	// private storage path or impose one on other valid implementations.
	dir := filepath.Join(cl.workDir, "node_"+follower)
	wal, e := s68LastPublicWAL(dir)
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	tailChecked := false
	if wal != "" {
		f, e := os.OpenFile(wal, os.O_WRONLY|os.O_APPEND, 0)
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		_, e = f.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF, 0, 0, 0})
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return CustomRunResult{Message: fmt.Sprintf("torn WAL append: %v %v", e, closeErr)}
		}
		if e = cl.RestartNode(follower); e != nil {
			return CustomRunResult{Message: fmt.Sprintf("torn-tail restart: %v", e)}
		}
		if _, e = s68Checkpoint(cl, nodes, 6, true); e != nil {
			return CustomRunResult{Message: fmt.Sprintf("cluster after torn-tail restart: %v", e)}
		}
		// Force a quorum containing the revived follower.
		cl.SetPartitions([][]string{{leader, follower}, s68OtherNodes(nodes, leader, follower)})
		if _, e = s68Checkpoint(cl, []string{leader, follower}, 7, true); e != nil {
			return CustomRunResult{Message: fmt.Sprintf("recovered follower quorum: %v", e)}
		}
		cl.SetPartitions(nil)
		if _, e = cl.CrashNode(follower); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		recovered, e := os.ReadFile(wal)
		if e != nil && !os.IsNotExist(e) {
			return CustomRunResult{Message: e.Error()}
		}
		if e == nil && !s68PublicWALValid(recovered) {
			return CustomRunResult{Message: "torn public WAL segment still contains malformed tail after recovery"}
		}
		tailChecked = true
	}

	_ = cl.Close()
	st := cl.Stats()
	if rMiss.Body["type"] != "error" || missCode != 20 || (rFoll.Body["type"] != "write_ok" && (rFoll.Body["type"] != "error" || follCode != 11)) || rCasFail.Body["type"] != "error" || casCode != 22 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("expected miss=20(%d) follower temporarily unavailable or write_ok (%d) cas=22(%d)", missCode, follCode, casCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("adversarial Raft codes, forwarding allowance and stale-term vote denial verified; public #47 WAL torn-tail exercise=%v", tailChecked)}
}

// s68LeaderTracker serializes failover discovery across the concurrent clients.
// A failed operation stays in the history; refreshing the endpoint is for the
// *next* operation, not a retry of a potentially committed write or CAS.
type s68LeaderTracker struct {
	mu       sync.Mutex
	node     string
	epoch    uint64
	discover func() (string, error)
}

func (t *s68LeaderTracker) target() (string, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.node, t.epoch
}

func (t *s68LeaderTracker) after(epoch uint64, outcome s7HistoryOutcome) {
	if outcome != s7OutcomeInfo {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if epoch != t.epoch {
		return // a concurrent client already refreshed this generation
	}
	if leader, err := t.discover(); err == nil && leader != "" {
		t.node = leader
	}
	t.epoch++
}

// Find a valid #47-format segment using the public CRC framing. Non-WAL
// artifacts and differently formatted private persistence are not targets.
func s68LastPublicWAL(dir string) (string, error) {
	var last string
	e := filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".wal") {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if len(b) < 21 {
			return nil
		}

		if s68PublicWALValid(b) && (last == "" || path > last) {
			last = path
		}
		return nil
	})
	return last, e
}

func s68PublicWALValid(b []byte) bool {
	for off := 0; off < len(b); {
		if len(b)-off < 21 {
			return false
		}
		k, v := uint64(binary.BigEndian.Uint32(b[off+12:off+16])), uint64(binary.BigEndian.Uint32(b[off+16:off+20]))
		n := uint64(21) + k + v
		if n > uint64(len(b)-off) || binary.BigEndian.Uint32(b[off:off+4]) != crc32.ChecksumIEEE(b[off+4:off+int(n)]) {
			return false
		}
		off += int(n)
	}
	return true
}

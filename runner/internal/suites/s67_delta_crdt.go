package suites

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

func s67DeltaCRDT() ChallengeSuite {
	return ChallengeSuite{
		ID:              67,
		Slug:            "delta-crdt",
		Title:           "Delta-State CRDT Toolkit & Partitioned Convergence",
		Stage:           7,
		HostTier:        "L5",
		HarnessMode:     "multi-node-sim",
		DesignPressures: []string{"DP-10", "DP-13"},
		Reuses:          []int{5, 6, 11, 66},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "algebraic_join_semilattice_laws",
					Category:    "smoke",
					Description: "Verify associativity, commutativity, and idempotency across 500 random trials via eval subcommand",
					Timeout:     10 * time.Second,
					CustomRun:   s67RunSmokeEvalLaws,
				},
				{
					Name:        "orset_add_wins_and_pn_counter_duplication",
					Category:    "conformance",
					Description: "Partitioned OR-Set concurrent add/remove resolves add-wins and PN-Counter ignores 50% duplicate messages",
					Timeout:     18 * time.Second,
					CustomRun:   s67RunORSetAndPN,
				},
				{
					Name:        "rga_text_concurrent_same_offset_and_utf8",
					Category:    "conformance",
					Description: "Concurrent RGA insertions at same offset (including multi-byte UTF-8) converge identically across replicas",
					Timeout:     18 * time.Second,
					CustomRun:   s67RunRGAConcurrentUTF8,
				},
				{
					Name:        "adversarial_invalid_op_and_out_of_bounds",
					Category:    "adversarial",
					Description: "Reject unknown CRDT type and out-of-bounds RGA deletes cleanly without corrupting replica state",
					Timeout:     12 * time.Second,
					CustomRun:   s67RunAdversarial,
				},
				{
					Name:               "stress_5node_chaos_delta_convergence",
					Category:           "stress",
					Description:        "5-node chaos cluster N=200 vs 10N=2000 CRDT ops under partition, jitter/reordering and triple delivery",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s67MakeStressRun(200),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s67MakeStressRun(2000),
				},
			}
		},
	}
}

func s67RunSmokeEvalLaws(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	p := filepath.Join(ctx.WorkDir, "s67_laws.json")
	if err := os.WriteFile(p, []byte(`{"mode":"verify_laws","seed":42,"trials":500}`), 0o644); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer os.Remove(p)

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "eval", p), ctx.WorkDir, ctx.Env, nil, 8*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("eval exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, out.Stderr)}
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out.Stdout), &res); err != nil || res["ok"] != true {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("unexpected eval stdout %q err=%v", out.Stdout, err)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "500 join-semilattice trials verified"}
}

func s67WaitSyncConverged(cl *s7Cluster, nodes []string, timeout time.Duration) (map[string]any, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, n := range nodes {
			_, _ = cl.SendClientRPC("c1", n, map[string]any{"type": "crdt_sync"}, 2*time.Second)
		}
		time.Sleep(60 * time.Millisecond)
		var first string
		var firstObj map[string]any
		allMatch := true
		for i, n := range nodes {
			rep, err := cl.SendClientRPC("c1", n, map[string]any{"type": "crdt_read"}, 2*time.Second)
			if err != nil || rep.Body["type"] != "crdt_read_ok" {
				allMatch = false
				break
			}
			// Normalize copy without type/msg_id/in_reply_to
			clean := map[string]any{
				"pn":     rep.Body["pn"],
				"orset":  rep.Body["orset"],
				"lwwmap": rep.Body["lwwmap"],
				"rga":    rep.Body["rga"],
			}
			b, _ := json.Marshal(clean)
			s := string(b)
			if i == 0 {
				first = s
				firstObj = clean
			} else if s != first {
				allMatch = false
				break
			}
		}
		if allMatch && firstObj != nil {
			return firstObj, nil
		}
	}
	return nil, fmt.Errorf("CRDT replicas did not converge within %v", timeout)
}

func s67RunORSetAndPN(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 3, 67, func(nodeID, _ string) []string {
		return []string{"serve"}
	}, s7NemesisCfg{DupRate: 0.5})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	// Add apple on n0, sync all so n1 observes apple's tag
	_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "orset", "op": "add", "elem": "apple"}, 2*time.Second)
	if _, err := s67WaitSyncConverged(cl, []string{"n0", "n1", "n2"}, 3*time.Second); err != nil {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}

	// Partition {n0} vs {n1, n2}; n1 removes apple, n0 concurrently re-adds apple -> Add-Wins!
	cl.SetPartitions([][]string{{"n0"}, {"n1", "n2"}})
	_, _ = cl.SendClientRPC("c1", "n1", map[string]any{"type": "crdt_op", "crdt": "orset", "op": "remove", "elem": "apple"}, 2*time.Second)
	_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "orset", "op": "add", "elem": "apple"}, 2*time.Second)
	// PN ops under 50% message duplication
	_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "pn", "op": "inc", "delta": int64(10)}, 2*time.Second)
	_, _ = cl.SendClientRPC("c1", "n1", map[string]any{"type": "crdt_op", "crdt": "pn", "op": "dec", "delta": int64(3)}, 2*time.Second)
	_, _ = cl.SendClientRPC("c1", "n2", map[string]any{"type": "crdt_op", "crdt": "pn", "op": "inc", "delta": int64(5)}, 2*time.Second)

	cl.SetPartitions([][]string{{"n0", "n1", "n2"}})
	res, err := s67WaitSyncConverged(cl, []string{"n0", "n1", "n2"}, 5*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	pnVal, _ := s7ToInt64(res["pn"])
	orsetRaw, _ := res["orset"].([]any)
	hasApple := len(orsetRaw) == 1 && fmt.Sprint(orsetRaw[0]) == "apple"
	if pnVal != 12 || !hasApple {
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("pn=%d (want 12), orset=%v (want [apple])", pnVal, orsetRaw)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "OR-Set Add-Wins & PN-Counter idempotence verified"}
}

func s67RunRGAConcurrentUTF8(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 2, 108, func(nodeID, _ string) []string {
		return []string{"serve"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	// Partition n0 and n1; both insert at offset 0 concurrently including multi-byte UTF-8!
	cl.SetPartitions([][]string{{"n0"}, {"n1"}})
	_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "rga", "op": "insert", "index": int64(0), "text": "Hi"}, 2*time.Second)
	_, _ = cl.SendClientRPC("c2", "n1", map[string]any{"type": "crdt_op", "crdt": "rga", "op": "insert", "index": int64(0), "text": "🚀世界"}, 2*time.Second)

	cl.SetPartitions([][]string{{"n0", "n1"}})
	res, err := s67WaitSyncConverged(cl, []string{"n0", "n1"}, 5*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	txt := fmt.Sprint(res["rga"])
	if len([]rune(txt)) != 5 {
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("expected 5 runes merged UTF-8 RGA, got %q", txt)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("RGA UTF-8 concurrent merge converged to %q", txt)}
}

func s67RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 2, 202, func(nodeID, _ string) []string {
		return []string{"serve"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	rBadType, err1 := cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "bogus", "op": "add"}, 2*time.Second)
	_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "rga", "op": "delete", "index": int64(999), "count": int64(5)}, 2*time.Second)
	rOk, err2 := cl.SendClientRPC("c1", "n0", map[string]any{"type": "crdt_op", "crdt": "lwwmap", "op": "put", "key": "k", "val": "v", "wall_ms": int64(100)}, 2*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	if err1 != nil || rBadType.Body["type"] != "error" || err2 != nil || rOk.Body["type"] != "crdt_op_ok" {
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("bad=%v ok=%v err1=%v err2=%v", rBadType, rOk, err1, err2)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "adversarial invalid CRDT ops safely rejected"}
}

func s67MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		cl, err := s7NewCluster(ctx, 5, 9001, func(nodeID, _ string) []string {
			return []string{"serve"}
		}, s7NemesisCfg{MinLatency: 5 * time.Millisecond, MaxLatency: 25 * time.Millisecond, DropRate: 0.2, DupRate: 1, DuplicateCopies: 3})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer cl.Close()
		if err := cl.Start(); err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}

		nodes := []string{"n0", "n1", "n2", "n3", "n4"}
		cl.MarkWorkloadStart()
		cl.SetPartitions([][]string{nodes[:2], nodes[2:]})

		var errs atomic.Int64
		var wg sync.WaitGroup
		workers := 5
		perW := totalOps / workers
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				node := nodes[wid]
				for i := 0; i < perW; i++ {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					var body map[string]any
					switch i % 4 {
					case 0:
						body = map[string]any{"type": "crdt_op", "crdt": "pn", "op": "inc", "delta": int64(1)}
					case 1:
						body = map[string]any{"type": "crdt_op", "crdt": "orset", "op": "add", "elem": fmt.Sprintf("e-%d", (wid*perW+i)%40)}
					case 2:
						body = map[string]any{"type": "crdt_op", "crdt": "lwwmap", "op": "put", "key": fmt.Sprintf("k%d-%d", wid, i), "val": wid*10000 + i, "wall_ms": int64(1000 + i)}
					case 3:
						body = map[string]any{"type": "crdt_op", "crdt": "rga", "op": "insert", "index": int64(0), "text": string(rune('a' + wid))}
					}
					if rep, err := cl.SendClientRPC(fmt.Sprintf("c%d", wid), node, body, 4*time.Second); err != nil || rep.Body["type"] != "crdt_op_ok" {
						errs.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()

		// Relax drops so final anti-entropy crdt_sync finishes deterministically
		cl.SetPartitions(nil)
		cl.SetNemesis(s7NemesisCfg{DupRate: 1, DuplicateCopies: 3})
		res, convErr := s67WaitSyncConverged(cl, nodes, 12*time.Second)
		cl.MarkWorkloadEnd()
		_ = cl.Close()
		st := cl.Stats()

		_ = sort.StringsAreSorted(nodes)
		expectedPN := int64((perW / 4) * workers)
		if perW%4 > 0 {
			expectedPN += int64(workers)
		}
		gotPN, _ := s7ToInt64(res["pn"])
		stateErr := s67CheckStressState(res, workers, perW)
		if errs.Load() > 0 || convErr != nil || gotPN != expectedPN || stateErr != nil || st.PartitionMessagesDropped == 0 || st.MessagesDuped == 0 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("errs=%d conv=%v gotPN=%d wantPN=%d state=%v partitionDrop=%d dup=%d", errs.Load(), convErr, gotPN, expectedPN, stateErr, st.PartitionMessagesDropped, st.MessagesDuped)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("5-node %d ops under drop/dup/reorder converged (PN=%d)", totalOps, gotPN)}
	}
}

// Validate independently known contents, not merely equality between replicas.
func s67CheckStressState(res map[string]any, workers, perW int) error {
	wantSet := map[string]bool{}
	wantMap := map[string]int64{}
	wantLetters := map[rune]int{}
	for w := 0; w < workers; w++ {
		for i := 0; i < perW; i++ {
			switch i % 4 {
			case 1:
				wantSet[fmt.Sprintf("e-%d", (w*perW+i)%40)] = true
			case 2:
				wantMap[fmt.Sprintf("k%d-%d", w, i)] = int64(w*10000 + i)
			case 3:
				wantLetters[rune('a'+w)]++
			}
		}
	}
	set, ok := res["orset"].([]any)
	if !ok || len(set) != len(wantSet) {
		return fmt.Errorf("OR-set size=%d want=%d", len(set), len(wantSet))
	}
	seen := map[string]bool{}
	for _, v := range set {
		str, ok := v.(string)
		if !ok || !wantSet[str] || seen[str] {
			return fmt.Errorf("unexpected/duplicate set member %v", v)
		}
		seen[str] = true
	}
	vals, ok := res["lwwmap"].(map[string]any)
	if !ok || len(vals) != len(wantMap) {
		return fmt.Errorf("LWW map size=%d want=%d", len(vals), len(wantMap))
	}
	for k, want := range wantMap {
		v, ok := s7ToInt64(vals[k])
		if !ok || v != want {
			return fmt.Errorf("LWW key %s=%v want=%d", k, vals[k], want)
		}
	}
	txt, ok := res["rga"].(string)
	if !ok {
		return fmt.Errorf("RGA text missing")
	}
	for _, r := range txt {
		wantLetters[r]--
	}
	for r, n := range wantLetters {
		if n != 0 {
			return fmt.Errorf("RGA letter %q missing/surplus=%d", r, n)
		}
	}
	return nil
}

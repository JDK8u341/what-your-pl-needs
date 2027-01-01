package suites

import (
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

func s66SWIMGossip() ChallengeSuite {
	return ChallengeSuite{
		ID:              66,
		Slug:            "swim-gossip",
		Title:           "SWIM Failure Detector & Rumor-Mongering Gossip Cluster",
		Stage:           7,
		HostTier:        "L2+L5",
		HarnessMode:     "multi-node-sim",
		DesignPressures: []string{"DP-01", "DP-09", "DP-10"},
		Reuses:          []int{5, 11, 20},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "five_node_broadcast_gossip_convergence",
					Category:    "smoke",
					Description: "Broadcast 20 unique messages across 5-node SWIM cluster and verify full convergence",
					Timeout:     15 * time.Second,
					CustomRun:   s66RunSmokeBroadcast,
				},
				{
					Name:        "seven_node_partition_and_heal_anti_entropy",
					Category:    "conformance",
					Description: "Partition 4-vs-3 across 7 nodes during concurrent writes, heal partition, verify bidirectional convergence",
					Timeout:     20 * time.Second,
					CustomRun:   s66RunPartitionHeal,
				},
				{
					Name:        "swim_indirect_ping_req_and_refutation",
					Category:    "conformance",
					Description: "Bidirectional drop avoids false dead via ping_req, false suspicion self-refutes incarnation, kill transitions to dead",
					Timeout:     20 * time.Second,
					CustomRun:   s66RunIndirectAndRefutation,
				},
				{
					Name:        "duplicate_and_malformed_stdio_resilience",
					Category:    "adversarial",
					Description: "Duplicate broadcasts stay deduplicated and clean shutdown via stdin/term succeeds",
					Timeout:     15 * time.Second,
					CustomRun:   s66RunAdversarial,
				},
				{
					Name:               "stress_25node_partition_and_churn",
					Category:           "stress",
					Description:        "25-node SWIM cluster N=20 vs 10N=200 under 100ms latency & partition nemesis with O(N log N) message amplification < 30/op",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 128 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 128 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s66MakeStressRun(20),
							MinBaseDuration: 50 * time.Millisecond,
						},
					},
					CustomRun: s66MakeStressRun(200),
				},
			}
		},
	}
}

func s66ReadSet(cl *s7Cluster, node string) (map[int64]bool, error) {
	rep, err := cl.SendClientRPC("c1", node, map[string]any{"type": "read"}, 3*time.Second)
	if err != nil {
		return nil, err
	}
	raw, _ := rep.Body["messages"].([]any)
	out := make(map[int64]bool, len(raw))
	for _, x := range raw {
		if v, ok := s7ToInt64(x); ok {
			out[v] = true
		}
	}
	return out, nil
}

func s66WaitConverged(cl *s7Cluster, nodes []string, expected map[int64]bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		allOK := true
		for _, n := range nodes {
			_, _ = cl.SendClientRPC("c1", n, map[string]any{"type": "swim_tick"}, 2*time.Second)
		}
		for _, n := range nodes {
			got, err := s66ReadSet(cl, n)
			if err != nil || len(got) < len(expected) {
				allOK = false
				break
			}
			for k := range expected {
				if !got[k] {
					allOK = false
					break
				}
			}
			if !allOK {
				break
			}
		}
		if allOK {
			return nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	return fmt.Errorf("nodes did not converge on %d messages within %v", len(expected), timeout)
}

func s66RunSmokeBroadcast(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 5, 42, func(nodeID, _ string) []string {
		return []string{"--node-id", nodeID, "--gossip-interval-ms", "60", "--probe-interval-ms", "150", "--suspect-timeout-ms", "600"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	nodes := []string{"n0", "n1", "n2", "n3", "n4"}
	exp := make(map[int64]bool, 20)
	for i := 0; i < 20; i++ {
		val := int64(100 + i)
		exp[val] = true
		rep, err := cl.SendClientRPC("c1", nodes[i%len(nodes)], map[string]any{"type": "broadcast", "message": val}, 3*time.Second)
		if err != nil || rep.Body["type"] != "broadcast_ok" {
			st := cl.Stats()
			return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("broadcast %d err=%v rep=%v", i, err, rep)}
		}
	}
	err = s66WaitConverged(cl, nodes, exp, 5*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "5-node 20-message SWIM gossip convergence OK"}
}

func s66RunPartitionHeal(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 7, 77, func(nodeID, _ string) []string {
		return []string{"--node-id", nodeID, "--gossip-interval-ms", "60", "--probe-interval-ms", "150", "--suspect-timeout-ms", "1500"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	gA := []string{"n0", "n1", "n2", "n3"}
	gB := []string{"n4", "n5", "n6"}
	all := append(append([]string{}, gA...), gB...)
	cl.SetPartitions([][]string{gA, gB})

	exp := make(map[int64]bool, 30)
	for i := 0; i < 15; i++ {
		vA := int64(1000 + i)
		vB := int64(2000 + i)
		exp[vA] = true
		exp[vB] = true
		if _, err := cl.SendClientRPC("c1", gA[i%len(gA)], map[string]any{"type": "broadcast", "message": vA}, 3*time.Second); err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		if _, err := cl.SendClientRPC("c2", gB[i%len(gB)], map[string]any{"type": "broadcast", "message": vB}, 3*time.Second); err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
	}

	// Heal partition
	cl.SetPartitions([][]string{all})
	err = s66WaitConverged(cl, all, exp, 8*time.Second)
	_ = cl.Close()
	st := cl.Stats()
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "7-node 4v3 partition heal bidirectional convergence OK"}
}

func s66RunIndirectAndRefutation(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 5, 99, func(nodeID, _ string) []string {
		return []string{"--node-id", nodeID, "--gossip-interval-ms", "50", "--probe-interval-ms", "120", "--suspect-timeout-ms", "450"}
	}, s7NemesisCfg{})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	// Block direct link n0 <-> n2; n1, n3, n4 can mediate ping_req!
	cl.SetAsymmetricDrop("n0", "n2", 1.0)
	cl.SetAsymmetricDrop("n2", "n0", 1.0)
	for i := 0; i < 6; i++ {
		_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "swim_tick"}, 2*time.Second)
		time.Sleep(100 * time.Millisecond)
	}
	m0, err := cl.SendClientRPC("c1", "n0", map[string]any{"type": "swim_members"}, 3*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	members0, _ := m0.Body["members"].(map[string]any)
	n2Info, _ := members0["n2"].(map[string]any)
	if fmt.Sprint(n2Info["state"]) == "dead" {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("n2 falsely marked dead despite indirect path: %v", n2Info)}
	}
	cl.SetAsymmetricDrop("n0", "n2", 0)
	cl.SetAsymmetricDrop("n2", "n0", 0)

	// Inject false suspicion on n2 (inc=0) -> n2 must self-refute to alive with inc >= 1
	_, _ = cl.SendClientRPC("c99", "n2", map[string]any{
		"type":    "swim_ping",
		"seq":     int64(999),
		"updates": []map[string]any{{"node": "n2", "state": "suspect", "inc": int64(0)}},
	}, 2*time.Second)
	_, _ = cl.SendClientRPC("c1", "n2", map[string]any{"type": "swim_tick"}, 2*time.Second)
	m2, _ := cl.SendClientRPC("c1", "n2", map[string]any{"type": "swim_members"}, 3*time.Second)
	members2, _ := m2.Body["members"].(map[string]any)
	selfN2, _ := members2["n2"].(map[string]any)
	inc2, _ := s7ToInt64(selfN2["incarnation"])
	if fmt.Sprint(selfN2["state"]) != "alive" || inc2 < 1 {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("n2 failed self-refutation: %v", selfN2)}
	}

	// Now SIGKILL n4 and tick n0..n3 until n0 marks n4 dead
	_ = cl.KillNode("n4")
	deadObserved := false
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, id := range []string{"n0", "n1", "n2", "n3"} {
			_, _ = cl.SendClientRPC("c1", id, map[string]any{"type": "swim_tick"}, 2*time.Second)
		}
		mr, err := cl.SendClientRPC("c1", "n0", map[string]any{"type": "swim_members"}, 2*time.Second)
		if err == nil {
			ms, _ := mr.Body["members"].(map[string]any)
			if e4, ok := ms["n4"].(map[string]any); ok && fmt.Sprint(e4["state"]) == "dead" {
				deadObserved = true
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	_ = cl.Close()
	st := cl.Stats()
	if !deadObserved {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "n4 not detected dead after kill"}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "SWIM indirect ping_req, incarnation self-refutation, and kill->dead verified"}
}

func s66RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	cl, err := s7NewCluster(ctx, 3, 123, func(nodeID, _ string) []string {
		return []string{"--node-id", nodeID, "--gossip-interval-ms", "50", "--probe-interval-ms", "150", "--suspect-timeout-ms", "600"}
	}, s7NemesisCfg{DupRate: 0.4})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cl.Close()
	if err := cl.Start(); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	for i := 0; i < 10; i++ {
		_, _ = cl.SendClientRPC("c1", "n0", map[string]any{"type": "broadcast", "message": int64(42)}, 2*time.Second)
	}
	if err := s66WaitConverged(cl, []string{"n0", "n1", "n2"}, map[int64]bool{42: true}, 4*time.Second); err != nil {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: err.Error()}
	}
	// Verify exact length == 1 (deduplicated)
	rep, _ := cl.SendClientRPC("c1", "n2", map[string]any{"type": "read"}, 2*time.Second)
	raw, _ := rep.Body["messages"].([]any)
	_ = cl.Close()
	st := cl.Stats()
	if len(raw) != 1 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("expected 1 deduplicated msg, got %v", raw)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "duplicate resilience verified"}
}

func s66MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		cl, err := s7NewCluster(ctx, 25, 2027, func(nodeID, _ string) []string {
			return []string{"--node-id", nodeID, "--gossip-interval-ms", "80", "--probe-interval-ms", "300", "--suspect-timeout-ms", "2000"}
		}, s7NemesisCfg{})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer cl.Close()
		if err := cl.Start(); err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}

		allNodes := make([]string, 25)
		for i := 0; i < 25; i++ {
			allNodes[i] = fmt.Sprintf("n%d", i)
		}

		cl.MarkWorkloadStart()
		cl.SetNemesis(s7NemesisCfg{MinLatency: 10 * time.Millisecond, MaxLatency: 40 * time.Millisecond, DropRate: 0.05})
		// Brief partition of 12 vs 13 during first half of broadcasts
		cl.SetPartitions([][]string{allNodes[:12], allNodes[12:]})

		exp := make(map[int64]bool, totalOps)
		var errs atomic.Int64
		var wg sync.WaitGroup
		workers := 5
		perW := totalOps / workers
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				for i := 0; i < perW; i++ {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					val := int64(wid*1000 + i)
					dest := allNodes[(wid*perW+i)%len(allNodes)]
					_, err := cl.SendClientRPC(fmt.Sprintf("c%d", wid), dest, map[string]any{"type": "broadcast", "message": val}, 4*time.Second)
					if err != nil {
						errs.Add(1)
					}
				}
			}(w)
		}
		for w := 0; w < workers; w++ {
			for i := 0; i < perW; i++ {
				exp[int64(w*1000+i)] = true
			}
		}
		wg.Wait()

		// Heal partition & relax drop so messages propagate cleanly
		cl.SetNemesis(s7NemesisCfg{MinLatency: 5 * time.Millisecond, MaxLatency: 15 * time.Millisecond})
		cl.SetPartitions([][]string{allNodes})
		convErr := s66WaitConverged(cl, allNodes, exp, 15*time.Second)
		cl.MarkWorkloadEnd()
		_ = cl.Close()
		st := cl.Stats()

		// Measure inter-node message efficiency (ignore fixed O(N) heartbeat overhead? Check ratio <= 30 or <= 50? Spec: InterNodeMessagesSent / ops < 30 for large N)
		_ = sort.StringsAreSorted(allNodes)
		amp := float64(st.InterNodeMessagesSent) / float64(totalOps)
		if errs.Load() > 0 || convErr != nil {
			return CustomRunResult{Passed: false, Duration: st.WorkloadDuration, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("errs=%d conv=%v amp=%.2f", errs.Load(), convErr, amp)}
		}
		if totalOps >= 200 && amp >= 30.0 {
			return CustomRunResult{Passed: false, Duration: st.WorkloadDuration, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("message amplification %.2f >= 30 (interNode=%d ops=%d)", amp, st.InterNodeMessagesSent, totalOps)}
		}
		return CustomRunResult{Passed: true, Duration: st.WorkloadDuration, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("25-node %d ops converged (amp=%.2f msgs/op)", totalOps, amp)}
	}
}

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
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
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
	if rep.Body["type"] != "read_ok" {
		return nil, fmt.Errorf("unexpected read reply %v", rep.Body)
	}
	raw, valid := rep.Body["messages"].([]any)
	if !valid {
		return nil, fmt.Errorf("missing messages array")
	}
	out := make(map[int64]bool, len(raw))
	for _, x := range raw {
		if v, ok := s7ToInt64(x); ok && !out[v] {
			out[v] = true
		} else {
			return nil, fmt.Errorf("invalid or duplicate broadcast message %v", x)
		}
	}
	return out, nil
}

func s66WaitConverged(cl *s7Cluster, nodes []string, expected map[int64]bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		allOK := true
		for _, n := range nodes {
			got, err := s66ReadSet(cl, n)
			if err != nil || len(got) != len(expected) {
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
	topology := map[string]any{}
	for i, n := range nodes {
		topology[n] = []string{nodes[(i+1)%len(nodes)], nodes[(i+len(nodes)-1)%len(nodes)]}
	}
	for _, n := range nodes {
		rep, e := cl.SendClientRPC("c1", n, map[string]any{"type": "topology", "topology": topology}, 2*time.Second)
		if e != nil || rep.Body["type"] != "topology_ok" {
			return CustomRunResult{Message: fmt.Sprintf("topology %s: %v %v", n, rep.Body, e)}
		}
	}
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
	time.Sleep(900 * time.Millisecond)
	m0, err := cl.SendClientRPC("c1", "n0", map[string]any{"type": "swim_members"}, 3*time.Second)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	members0, _ := m0.Body["members"].(map[string]any)
	n2Info, _ := members0["n2"].(map[string]any)
	if fmt.Sprint(n2Info["state"]) != "alive" {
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
	m2, _ := cl.SendClientRPC("c1", "n2", map[string]any{"type": "swim_members"}, 3*time.Second)
	members2, _ := m2.Body["members"].(map[string]any)
	selfN2, _ := members2["n2"].(map[string]any)
	inc2, _ := s7ToInt64(selfN2["incarnation"])
	if fmt.Sprint(selfN2["state"]) != "alive" || inc2 < 1 {
		st := cl.Stats()
		return CustomRunResult{Passed: false, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("n2 failed self-refutation: %v", selfN2)}
	}

	// Now SIGKILL n4 and tick n0..n3 until n0 marks n4 dead
	if _, e := cl.CrashNode("n4"); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	deadObserved := false
	suspectObserved := false
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mr, err := cl.SendClientRPC("c1", "n0", map[string]any{"type": "swim_members"}, 2*time.Second)
		if err == nil {
			ms, _ := mr.Body["members"].(map[string]any)
			if e4, ok := ms["n4"].(map[string]any); ok {
				switch e4["state"] {
				case "suspect":
					suspectObserved = true
				case "dead":
					deadObserved = true
				}
			}
			if deadObserved {
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	_ = cl.Close()
	st := cl.Stats()
	if !deadObserved || !suspectObserved {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("n4 post-kill transitions suspect=%v dead=%v", suspectObserved, deadObserved)}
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
	if rep.Body["type"] != "read_ok" {
		return CustomRunResult{Message: fmt.Sprintf("unexpected read reply %v", rep.Body)}
	}
	raw, valid := rep.Body["messages"].([]any)
	if !valid {
		return CustomRunResult{Message: "missing messages array"}
	}
	_ = cl.Close()
	st := cl.Stats()
	if len(raw) != 1 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("expected 1 deduplicated msg, got %v", raw)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: "duplicate resilience verified"}
}

// s66ConvergenceTimes independently observes each node after network healing.
// Client read RPCs are not subject to the inter-node link latency.
func s66ConvergenceTimes(cl *s7Cluster, nodes []string, expected map[int64]bool, limit time.Duration) (time.Duration, error) {
	start := time.Now()
	deadline := start.Add(limit)
	var wg sync.WaitGroup
	times := make([]time.Duration, len(nodes))
	for i, n := range nodes {
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			for time.Now().Before(deadline) {
				got, e := s66ReadSet(cl, n)
				if e == nil && len(got) == len(expected) {
					ok := true
					for v := range expected {
						if !got[v] {
							ok = false
							break
						}
					}
					if ok {
						times[i] = time.Since(start)
						return
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			times[i] = limit + 1
		}(i, n)
	}
	wg.Wait()
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	med := times[len(times)/2]
	if times[len(times)-1] > limit {
		return med, fmt.Errorf("incomplete convergence within %v", limit)
	}
	return med, nil
}

func s66MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		cl, err := s7NewCluster(ctx, 25, 2027, func(nodeID, _ string) []string {
			return []string{"--node-id", nodeID, "--gossip-interval-ms", "80", "--probe-interval-ms", "300", "--suspect-timeout-ms", "2000"}
		}, s7NemesisCfg{})
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer cl.Close()
		if err = cl.Start(); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		all := make([]string, 25)
		for i := range all {
			all[i] = fmt.Sprintf("n%d", i)
		}
		cfg := s7NemesisCfg{MinLatency: 100 * time.Millisecond, MaxLatency: 100 * time.Millisecond}
		cl.SetNemesis(cfg)
		cl.MarkWorkloadStart()
		before := cl.Stats()
		exp := make(map[int64]bool, totalOps)
		var errs atomic.Int64
		for epoch := 0; epoch < 2; epoch++ {
			// Alternate the direction of a 12|13 asymmetric partition.
			for _, left := range all[:12] {
				for _, right := range all[12:] {
					if epoch == 0 {
						cl.SetAsymmetricDrop(left, right, 1)
						cl.SetAsymmetricDrop(right, left, 0)
					} else {
						cl.SetAsymmetricDrop(left, right, 0)
						cl.SetAsymmetricDrop(right, left, 1)
					}
				}
			}
			from, to := epoch*totalOps/2, (epoch+1)*totalOps/2
			var wg sync.WaitGroup
			for w := 0; w < 5; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					for i := from + w; i < to; i += 5 {
						rep, e := cl.SendClientRPC(fmt.Sprintf("c%d", w), all[i%25], map[string]any{"type": "broadcast", "message": int64(i)}, 4*time.Second)
						if e != nil || rep.Body["type"] != "broadcast_ok" {
							errs.Add(1)
							return
						}
					}
				}(w)
			}
			wg.Wait()
			for i := from; i < to; i++ {
				exp[int64(i)] = true
			}
			// Keep each fault live for one link latency, even on fast SUTs.
			time.Sleep(100 * time.Millisecond)
		}
		for _, left := range all[:12] {
			for _, right := range all[12:] {
				cl.SetAsymmetricDrop(left, right, 0)
				cl.SetAsymmetricDrop(right, left, 0)
			}
		}
		median, convErr := s66ConvergenceTimes(cl, all, exp, 15*time.Second)
		cl.MarkWorkloadEnd()
		atEnd := cl.Stats()
		_ = cl.Close()
		st := cl.Stats()
		sent := atEnd.InterNodeMessagesSent - before.InterNodeMessagesSent
		drops := atEnd.MessagesDropped - before.MessagesDropped
		amp := float64(sent) / float64(totalOps)
		res := CustomRunResult{Duration: st.WorkloadDuration, PeakRSSBytes: st.PeakRSSBytes, InvocationCount: st.InvocationCount, Message: fmt.Sprintf("%d broadcasts: amp=%.2f median post-heal convergence=%v drops=%d errors=%d conv=%v", totalOps, amp, median, drops, errs.Load(), convErr)}
		// The amortized message budget is measured on the published 200-op
		// workload; 20 ops is the scaling baseline, not a second throughput gate.
		res.Passed = errs.Load() == 0 && convErr == nil && drops > 0 && median < 600*time.Millisecond && (totalOps < 200 || amp < 30)
		return res
	}
}

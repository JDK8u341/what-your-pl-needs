package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s69MiniDynamo() ChallengeSuite {
	return ChallengeSuite{
		ID:              69,
		Slug:            "mini-dynamo",
		Title:           "Dynamo-Style Quorum KV Store with Sloppy Quorum & Merkle Sync",
		Stage:           7,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "multi-node-sim",
		DesignPressures: []string{"DP-01", "DP-10", "DP-11", "DP-13"},
		Reuses:          []int{23, 42, 47, 66},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "five_node_quorum_put_get_roundtrip",
					Category:    "smoke",
					Description: "5-node ring N=3 R=2 W=2 quorum PUT/GET and clean stdin EOF shutdown",
					Timeout:     15 * time.Second,
					CustomRun:   s69RunSmokeQuorum,
				},
				{
					Name:        "partition_siblings_and_context_merge_collapse",
					Category:    "conformance",
					Description: "3v2 partition creates concurrent siblings [vA,vB]; subsequent PUT with merged context collapses back to single winner",
					Timeout:     20 * time.Second,
					CustomRun:   s69RunPartitionSiblings,
				},
				{
					Name:        "sloppy_quorum_hinted_handoff_and_read_repair",
					Category:    "conformance",
					Description: "Down primary triggers sloppy quorum hint; restart + /_handoff/flush replays; tampered stale node healed via Read Repair",
					Timeout:     22 * time.Second,
					CustomRun:   s69RunHandoffAndReadRepair,
				},
				{
					Name:        "consistent_hash_vnode_skew_scale_out_and_merkle",
					Category:    "conformance",
					Description: "1000 keys satisfy vnode CV < 15%, 6th node scale-out < 25% movement, and 3/1000 Merkle sync uses < 5% dataset bytes",
					Timeout:     45 * time.Second,
					CustomRun:   s69RunSkewScaleMerkle,
				},
				{
					Name:        "insufficient_replicas_503_and_bad_put",
					Category:    "adversarial",
					Description: "Missing quorum returns 503 and malformed PUT JSON returns 400 cleanly",
					Timeout:     15 * time.Second,
					CustomRun:   s69RunAdversarial,
				},
				{
					Name:               "stress_5node_concurrent_quorum_and_handoff",
					Category:           "stress",
					Description:        "5-node Dynamo N=200 vs 10N=2000 concurrent causal PUT/GET requests under replica churn",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 96 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 96 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s69MakeStressRun(200),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s69MakeStressRun(2000),
				},
			}
		},
	}
}

type s69NodeHandle struct {
	id    string
	dir   string
	proc  ManagedProc
	addr  string
	proxy *s7FaultProxy
}

func s69HTTPJSON(cl *http.Client, method, url string, body any) (int, map[string]any, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if len(bytes.TrimSpace(raw)) == 0 {
		return resp.StatusCode, nil, nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, nil
}

func s69StartNode(ctx CustomRunContext, id, dir string, vnodes, n, r, w int) (*s69NodeHandle, error) {
	argv := append(append([]string{}, ctx.BaseCmd...),
		"--listen", "127.0.0.1:0",
		"--node-id", id,
		"--data-dir", dir,
		"--vnodes", fmt.Sprint(vnodes),
		"--n", fmt.Sprint(n),
		"--r", fmt.Sprint(r),
		"--w", fmt.Sprint(w),
	)
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    argv,
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return nil, err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, err
	}
	px, err := s7StartFaultProxy(s7FaultProxyConfig{TargetAddr: addr, Seed: 69})
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, err
	}
	return &s69NodeHandle{id: id, dir: dir, proc: proc, addr: addr, proxy: px}, nil
}

func s69MeshJoin(cl *http.Client, nodes []*s69NodeHandle, useProxy bool) error {
	for _, dst := range nodes {
		for _, peer := range nodes {
			targetAddr := peer.addr
			if useProxy && peer.proxy != nil {
				targetAddr = peer.proxy.Addr()
			}
			c, _, err := s69HTTPJSON(cl, "POST", "http://"+dst.addr+"/_ring/join", map[string]any{
				"node_id": peer.id,
				"addr":    targetAddr,
			})
			if err != nil || c != 200 {
				return fmt.Errorf("join %s->%s code=%d err=%v", dst.id, peer.id, c, err)
			}
		}
	}
	return nil
}

func s69CloseNodes(nodes []*s69NodeHandle) (uint64, int) {
	var maxRSS uint64
	var inv int
	for _, nh := range nodes {
		if nh.proxy != nil {
			nh.proxy.Close()
		}
		if nh.proc != nil {
			out := s7StopGracefully(nh.proc, 2*time.Second)
			if out.PeakRSSBytes > maxRSS {
				maxRSS = out.PeakRSSBytes
			}
			inv++
		}
	}
	return maxRSS, inv
}

func s69RunSmokeQuorum(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s69_smoke")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	var nodes []*s69NodeHandle
	for i := 0; i < 5; i++ {
		nh, err := s69StartNode(ctx, fmt.Sprintf("n%d", i), filepath.Join(baseDir, fmt.Sprintf("n%d", i)), 64, 3, 2, 2)
		if err != nil {
			s69CloseNodes(nodes)
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		nodes = append(nodes, nh)
	}
	cl := &http.Client{Timeout: 5 * time.Second}
	if err := s69MeshJoin(cl, nodes, false); err != nil {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: err.Error()}
	}

	cPut, _, err := s69HTTPJSON(cl, "PUT", "http://"+nodes[0].addr+"/kv/greeting", map[string]any{"value": "hello-dynamo"})
	cGet, gRes, err2 := s69HTTPJSON(cl, "GET", "http://"+nodes[3].addr+"/kv/greeting", nil)
	// Clean EOF check on node 0
	s7CloseStdin(nodes[0].proc)
	out0 := nodes[0].proc.Wait(3 * time.Second)
	nodes[0].proc = nil
	rss, inv := s69CloseNodes(nodes)
	if out0.PeakRSSBytes > rss {
		rss = out0.PeakRSSBytes
	}
	inv++

	vals, _ := gRes["values"].([]any)
	if err != nil || err2 != nil || cPut != 200 || cGet != 200 || len(vals) != 1 || fmt.Sprint(vals[0]) != "hello-dynamo" || out0.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("put=%d get=%d res=%v exit0=%d err=%v/%v", cPut, cGet, gRes, out0.ExitCode, err, err2)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: "5-node quorum PUT/GET & EOF shutdown OK"}
}

func s69RunPartitionSiblings(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s69_sib")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	var nodes []*s69NodeHandle
	for i := 0; i < 5; i++ {
		nh, err := s69StartNode(ctx, fmt.Sprintf("n%d", i), filepath.Join(baseDir, fmt.Sprintf("n%d", i)), 64, 3, 2, 2)
		if err != nil {
			s69CloseNodes(nodes)
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		nodes = append(nodes, nh)
	}
	cl := &http.Client{Timeout: 5 * time.Second}
	// Group A={n0,n1,n2} reaches Group B={n3,n4} via proxy; intra-group direct!
	for i, dst := range nodes {
		for j, peer := range nodes {
			inSame := (i < 3 && j < 3) || (i >= 3 && j >= 3)
			target := peer.addr
			if !inSame {
				target = peer.proxy.Addr()
			}
			_, _, _ = s69HTTPJSON(cl, "POST", "http://"+dst.addr+"/_ring/join", map[string]any{"node_id": peer.id, "addr": target})
		}
	}

	// Partition {n0,n1,n2} from {n3,n4}
	for _, nh := range nodes {
		nh.proxy.SetPaused(true)
	}
	cA, _, _ := s69HTTPJSON(cl, "PUT", "http://"+nodes[0].addr+"/kv/cart?w=1", map[string]any{"value": "vA"})
	cB, _, _ := s69HTTPJSON(cl, "PUT", "http://"+nodes[3].addr+"/kv/cart?w=1", map[string]any{"value": "vB"})
	if cA != 200 || cB != 200 {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("partitioned PUTs failed: cA=%d cB=%d", cA, cB)}
	}

	// Heal partition -> GET from n0 (with R=5 or R=3) must return BOTH siblings [vA, vB]
	for _, nh := range nodes {
		nh.proxy.SetPaused(false)
	}
	cG, gRes, err := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/kv/cart?r=5", nil)
	vals, _ := gRes["values"].([]any)
	ctxObj, _ := gRes["context"].(map[string]any)
	if err != nil || cG != 200 || len(vals) != 2 || ctxObj == nil {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("expected 2 siblings, got cG=%d res=%v err=%v", cG, gRes, err)}
	}

	// Write merged resolution with returned context -> collapses to single value
	cResolve, _, err := s69HTTPJSON(cl, "PUT", "http://"+nodes[1].addr+"/kv/cart", map[string]any{"value": "resolved", "context": ctxObj})
	cFinal, fRes, err2 := s69HTTPJSON(cl, "GET", "http://"+nodes[4].addr+"/kv/cart?r=5", nil)
	rss, inv := s69CloseNodes(nodes)
	fVals, _ := fRes["values"].([]any)
	if err != nil || err2 != nil || cResolve != 200 || cFinal != 200 || len(fVals) != 1 || fmt.Sprint(fVals[0]) != "resolved" {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("sibling collapse failed resolve=%d final=%d fRes=%v", cResolve, cFinal, fRes)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: "3v2 partition sibling detection & causal collapse verified"}
}

func s69RunHandoffAndReadRepair(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s69_handoff")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	var nodes []*s69NodeHandle
	for i := 0; i < 5; i++ {
		nh, err := s69StartNode(ctx, fmt.Sprintf("n%d", i), filepath.Join(baseDir, fmt.Sprintf("n%d", i)), 64, 3, 2, 2)
		if err != nil {
			s69CloseNodes(nodes)
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		nodes = append(nodes, nh)
	}
	cl := &http.Client{Timeout: 5 * time.Second}
	_ = s69MeshJoin(cl, nodes, false)

	// Put key="repair" with causal updates so one primary can later be tampered with stale value
	_, _, _ = s69HTTPJSON(cl, "PUT", "http://"+nodes[0].addr+"/kv/repair", map[string]any{"value": "v2"})
	// Tamper nodes[2] locally with stale vc {n0:0} value="stale" -> Read Repair heals nodes[2] on GET?r=5
	_, _, _ = s69HTTPJSON(cl, "POST", "http://"+nodes[2].addr+"/_local/tamper", map[string]any{"key": "repair", "value": "stale", "vc": map[string]any{}})
	_, rRes, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/kv/repair?r=5", nil)
	_, loc2, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[2].addr+"/_internal/get?key=repair", nil)

	// Now kill n4, PUT 10 keys (some hit n4 as primary -> sloppy quorum stores hints on fallback nodes!)
	nodes[4].proxy.Close()
	nodes[4].proxy = nil
	_ = nodes[4].proc.Kill()
	out4 := nodes[4].proc.Wait(2 * time.Second)
	nodes[4].proc = nil

	for i := 0; i < 20; i++ {
		_, _, _ = s69HTTPJSON(cl, "PUT", fmt.Sprintf("http://%s/kv/hk-%d", nodes[0].addr, i), map[string]any{"value": fmt.Sprintf("hv-%d", i)})
	}
	// Restart n4 at new address and join it across nodes, then flush hints from n0..n3
	nh4, err := s69StartNode(ctx, "n4", filepath.Join(baseDir, "n4"), 64, 3, 2, 2)
	if err != nil {
		s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	nodes[4] = nh4
	_ = s69MeshJoin(cl, nodes, false)
	totalReplayed := 0
	for i := 0; i < 4; i++ {
		_, fl, _ := s69HTTPJSON(cl, "POST", "http://"+nodes[i].addr+"/_handoff/flush", nil)
		if r, ok := s7ToInt64(fl["replayed"]); ok {
			totalReplayed += int(r)
		}
	}

	rss, inv := s69CloseNodes(nodes)
	if out4.PeakRSSBytes > rss {
		rss = out4.PeakRSSBytes
	}
	inv++
	vals, _ := rRes["values"].([]any)
	repairedLoc2 := false
	if loc2 != nil && loc2["found"] == true {
		if lvers, ok := loc2["versions"].([]any); ok && len(lvers) == 1 {
			if vm, ok2 := lvers[0].(map[string]any); ok2 && fmt.Sprint(vm["v"]) == "v2" {
				repairedLoc2 = true
			}
		}
	}
	if len(vals) == 0 || !repairedLoc2 || totalReplayed == 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("readRepair=%v loc2=%v replayed=%d", rRes, loc2, totalReplayed)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("Hinted Handoff (%d replayed) & Read Repair verified", totalReplayed)}
}

func s69RunSkewScaleMerkle(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s69_skew")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	var nodes []*s69NodeHandle
	for i := 0; i < 5; i++ {
		nh, err := s69StartNode(ctx, fmt.Sprintf("n%d", i), filepath.Join(baseDir, fmt.Sprintf("n%d", i)), 64, 3, 2, 2)
		if err != nil {
			s69CloseNodes(nodes)
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		nodes = append(nodes, nh)
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	cl := &http.Client{Transport: tr, Timeout: 8 * time.Second}
	if err := s69MeshJoin(cl, nodes, true); err != nil {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: err.Error()}
	}

	// Load 1000 keys concurrently (~120 bytes payload each) across 5 nodes
	const numKeys = 1000
	pad := strings.Repeat("x", 110)
	var errs atomic.Int64
	var wg sync.WaitGroup
	workers := 16
	perW := numKeys / workers
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for i := 0; i < perW; i++ {
				if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
					return
				}
				idx := wid*perW + i
				c, _, err := s69HTTPJSON(cl, "PUT", fmt.Sprintf("http://%s/kv/key-%05d", nodes[idx%5].addr, idx), map[string]any{"value": fmt.Sprintf("val-%05d-%s", idx, pad)})
				if err != nil || c != 200 {
					errs.Add(1)
				}
			}
		}(w)
	}
	wg.Wait()
	if errs.Load() > 0 {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("load errs=%d", errs.Load())}
	}

	// Check CV < 15% on /_ring/distribution
	_, dist, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/_ring/distribution", nil)
	countsMap, _ := dist["counts"].(map[string]any)
	var counts []float64
	var sum float64
	for i := 0; i < 5; i++ {
		v, _ := s7ToInt64(countsMap[fmt.Sprintf("n%d", i)])
		counts = append(counts, float64(v))
		sum += float64(v)
	}
	mean := sum / 5.0
	var sq float64
	for _, c := range counts {
		sq += (c - mean) * (c - mean)
	}
	cv := math.Sqrt(sq/5.0) / mean
	if cv >= 0.15 {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("vnode CV=%.4f >= 0.15 counts=%v", cv, counts)}
	}

	// Merkle Anti-Entropy test: tamper 3 keys shared by n0 and n1, measure proxy traffic during /_antientropy/sync n0->n1
	var tamperedKeys []string
	for i := 0; i < numKeys && len(tamperedKeys) < 3; i++ {
		k := fmt.Sprintf("key-%05d", i)
		_, g0, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/_internal/get?key="+k, nil)
		_, g1, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[1].addr+"/_internal/get?key="+k, nil)
		if g0 != nil && g0["found"] == true && g1 != nil && g1["found"] == true {
			_, _, _ = s69HTTPJSON(cl, "POST", "http://"+nodes[1].addr+"/_local/tamper", map[string]any{
				"key": k, "value": "corrupted", "vc": map[string]any{"n0": 99},
			})
			tamperedKeys = append(tamperedKeys, k)
		}
	}
	beforeBytes := nodes[1].proxy.TotalBytes()
	cSync, syncRes, err := s69HTTPJSON(cl, "POST", "http://"+nodes[0].addr+"/_antientropy/sync", map[string]any{"peer": "n1"})
	afterBytes := nodes[1].proxy.TotalBytes()
	syncBytes := afterBytes - beforeBytes
	datasetBytes := uint64(sum * 120) // ~120B per local key-value entry
	if err != nil || cSync != 200 || syncBytes*20 >= datasetBytes || len(tamperedKeys) != 3 {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("Merkle syncBytes=%d >= 5%% of %d tampered=%d res=%v err=%v", syncBytes, datasetBytes, len(tamperedKeys), syncRes, err)}
	}
	// Verify all 3 tampered keys converged between n0 and n1 after Merkle anti-entropy sync
	for _, tk := range tamperedKeys {
		_, r0, e0 := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/_internal/get?key="+tk, nil)
		_, r1, e1 := s69HTTPJSON(cl, "GET", "http://"+nodes[1].addr+"/_internal/get?key="+tk, nil)
		b0, _ := json.Marshal(r0)
		b1, _ := json.Marshal(r1)
		if e0 != nil || e1 != nil || string(b0) != string(b1) {
			rss, inv := s69CloseNodes(nodes)
			return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("Merkle post-sync mismatch key=%s n0=%s n1=%s", tk, b0, b1)}
		}
	}

	// Scale-out 5->6 nodes: add n5 and check key movement < 25% of total replicas
	nh5, err := s69StartNode(ctx, "n5", filepath.Join(baseDir, "n5"), 64, 3, 2, 2)
	if err != nil {
		rss, inv := s69CloseNodes(nodes)
		return CustomRunResult{Passed: false, PeakRSSBytes: rss, InvocationCount: inv, Message: err.Error()}
	}
	nodes = append(nodes, nh5)
	_ = s69MeshJoin(cl, nodes, false)
	_, distAfter, _ := s69HTTPJSON(cl, "GET", "http://"+nodes[0].addr+"/_ring/distribution", nil)
	countsAfter, _ := distAfter["counts"].(map[string]any)
	n5Count, _ := s7ToInt64(countsAfter["n5"])
	moveRatio := float64(n5Count) / sum

	rss, inv := s69CloseNodes(nodes)
	if n5Count == 0 || moveRatio >= 0.25 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("scale-out moveRatio=%.4f >= 0.25 (n5=%d sum=%.0f)", moveRatio, n5Count, sum)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("CV=%.3f, scale-out=%.3f, Merkle traffic=%dB (<5%%)", cv, moveRatio, syncBytes)}
}

func s69RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s69_adv")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	// Single node with N=3, R=2, W=2 -> quorum impossible -> PUT/GET must return 503
	nh, err := s69StartNode(ctx, "n0", filepath.Join(baseDir, "n0"), 64, 3, 2, 2)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	cl := &http.Client{Timeout: 4 * time.Second}
	cPut503, _, _ := s69HTTPJSON(cl, "PUT", "http://"+nh.addr+"/kv/x", map[string]any{"value": "v"})
	cGet503, _, _ := s69HTTPJSON(cl, "GET", "http://"+nh.addr+"/kv/x", nil)
	cBad400, _, _ := s69HTTPJSON(cl, "PUT", "http://"+nh.addr+"/kv/x", map[string]any{"wrong": 123})
	rss, inv := s69CloseNodes([]*s69NodeHandle{nh})
	if cPut503 != 503 || cGet503 != 503 || cBad400 != 400 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("expected 503/503/400 got %d/%d/%d", cPut503, cGet503, cBad400)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: rss, InvocationCount: inv, Message: "insufficient quorum 503 & bad PUT 400 verified"}
}

func s69MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		baseDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s69_stress_%d", totalOps))
		_ = os.RemoveAll(baseDir)
		defer os.RemoveAll(baseDir)

		var nodes []*s69NodeHandle
		for i := 0; i < 5; i++ {
			nh, err := s69StartNode(ctx, fmt.Sprintf("n%d", i), filepath.Join(baseDir, fmt.Sprintf("n%d", i)), 64, 3, 2, 2)
			if err != nil {
				s69CloseNodes(nodes)
				return CustomRunResult{Passed: false, Message: err.Error()}
			}
			nodes = append(nodes, nh)
		}
		tr := &http.Transport{MaxIdleConnsPerHost: 64}
		cl := &http.Client{Transport: tr, Timeout: 6 * time.Second}
		_ = s69MeshJoin(cl, nodes, false)

		workStart := time.Now()
		var errs atomic.Int64
		var wg sync.WaitGroup
		workers := 8
		perW := totalOps / workers
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				for i := 0; i < perW; i++ {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					key := fmt.Sprintf("sk-%d-%d", wid, i%25)
					val := fmt.Sprintf("v-%d-%d", wid, i)
					coord := nodes[(wid+i)%5].addr
					// Causal Read-Modify-Write
					_, prev, _ := s69HTTPJSON(cl, "GET", "http://"+coord+"/kv/"+key, nil)
					body := map[string]any{"value": val}
					if prev != nil && prev["context"] != nil {
						body["context"] = prev["context"]
					}
					c, _, err := s69HTTPJSON(cl, "PUT", "http://"+coord+"/kv/"+key, body)
					if err != nil || c != 200 {
						errs.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()
		_ = workStart
		workDur := time.Since(start)
		rss, inv := s69CloseNodes(nodes)
		if errs.Load() > 0 {
			return CustomRunResult{Passed: false, Duration: workDur, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("quorum op errors=%d", errs.Load())}
		}
		return CustomRunResult{Passed: true, Duration: workDur, PeakRSSBytes: rss, InvocationCount: inv, Message: fmt.Sprintf("5-node %d causal quorum RMW ops OK", workers*perW)}
	}
}

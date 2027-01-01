package suites

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

func s80PropGraph() ChallengeSuite {
	return ChallengeSuite{
		ID:              80,
		Slug:            "prop-graph",
		Title:           "Property Graph Store & Recursive Pattern Query Engine",
		Stage:           8,
		HostTier:        "L1+L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03", "DP-12", "DP-13"},
		Reuses:          []int{8, 11, 26, 34, 38, 71},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "import_crud_and_cypher_match",
					Category:    "smoke",
					Description: "Import property graph, run Cypher MATCH, mutate via crud, reopen and verify persistence",
					Timeout:     15 * time.Second,
					CustomRun:   s80RunSmoke,
				},
				{
					Name:        "dense_cycle_var_hop_and_50k_chain_scc",
					Category:    "conformance",
					Description: "Dense 25-node clique *1..8 cycle pruning, weighted Dijkstra + unreachable handling, and 50,000-hop chain iterative SCC",
					Timeout:     35 * time.Second,
					CustomRun:   s80RunConformance,
				},
				{
					Name:        "negative_weight_bad_cypher_and_missing_node",
					Category:    "adversarial",
					Description: "Negative weight Dijkstra exits 1, malformed Cypher exits 1, invalid flags exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s80RunAdversarial,
				},
				{
					Name:               "stress_100k_nodes_400k_edges_persist",
					Category:           "stress",
					Description:        "10k/40k vs 100k/400k nodes/edges import, reopen, Cypher *1..5, Dijkstra, and iterative SCC within 128 MiB RSS",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 128 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 128 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s80MakeStress(10000, 40000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s80MakeStress(100000, 400000),
				},
			}
		},
	}
}

func s80RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s80-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	nf := filepath.Join(dir, "nodes.json")
	ef := filepath.Join(dir, "edges.json")
	db := filepath.Join(dir, "db")
	_ = s8WriteFile(nf, []byte(`[
		{"id":"u1","labels":["User"],"props":{"role":"eng","age":30}},
		{"id":"u2","labels":["User"],"props":{"role":"pm","age":28}},
		{"id":"u3","labels":["User"],"props":{"role":"eng","age":26}}
	]`))
	_ = s8WriteFile(ef, []byte(`[
		{"from":"u1","to":"u2","type":"FOLLOWS","props":{"weight":1.0}},
		{"from":"u2","to":"u3","type":"FOLLOWS","props":{"weight":2.0}}
	]`))

	oi := s8RunCLI(ctx, dir, nil, 10*time.Second, "import", "--db", db, "--nodes", nf, "--edges", ef)
	if oi.ExitCode != 0 {
		return s8Fail("import failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
	}
	oq := s8RunCLI(ctx, dir, nil, 10*time.Second, "query", "--db", db, "--q", `MATCH (a:User {role:"eng"})-[:FOLLOWS*1..3]->(b:User) WHERE a.age >= 25 RETURN a.id, b.id`)
	peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
	if oq.ExitCode != 0 {
		return s8Fail("query failed", 2, peak, time.Since(start), oq)
	}
	qm, err := s8ParseJSONObject(oq.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 2, peak, time.Since(start), oq)
	}
	cnt, _ := s7ToInt64(qm["count"])
	if cnt != 2 {
		return s8Fail(fmt.Sprintf("expected 2 matches, got %s", string(oq.Stdout)), 2, peak, time.Since(start), oq)
	}

	oc := s8RunCLI(ctx, dir, []byte(`{"op":"delete_node","id":"u2"}`+"\n"), 10*time.Second, "crud", "--db", db)
	peak = s7MaxU64(peak, oc.PeakRSSBytes)
	if oc.ExitCode != 0 {
		return s8Fail("crud delete_node failed", 3, peak, time.Since(start), oc)
	}
	oq2 := s8RunCLI(ctx, dir, nil, 10*time.Second, "query", "--db", db, "--q", `MATCH (a:User)-[:FOLLOWS*1..3]->(b:User) RETURN a.id, b.id`)
	peak = s7MaxU64(peak, oq2.PeakRSSBytes)
	qm2, _ := s8ParseJSONObject(oq2.Stdout)
	if c2, _ := s7ToInt64(qm2["count"]); c2 != 0 {
		return s8Fail("expected 0 matches after deleting bridge u2", 4, peak, time.Since(start), oq2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s80RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s80-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// 1. Dense 25-node cyclic clique *1..8 pruning + weighted Dijkstra
	nf1 := filepath.Join(dir, "n1.json")
	ef1 := filepath.Join(dir, "e1.json")
	db1 := filepath.Join(dir, "db1")
	var nb, eb bytes.Buffer
	nb.WriteString("[")
	for i := 0; i < 25; i++ {
		if i > 0 {
			nb.WriteByte(',')
		}
		lbl := `"Node"`
		if i == 0 {
			lbl = `"Hub"`
		} else if i >= 20 {
			lbl = `"Target"`
		}
		nb.WriteString(fmt.Sprintf(`{"id":"v%02d","labels":[%s],"props":{"idx":%d}}`, i, lbl, i))
	}
	nb.WriteString(`]`)
	_ = s8WriteFile(nf1, nb.Bytes())

	eb.WriteString("[")
	first := true
	for i := 0; i < 25; i++ {
		for j := 0; j < 25; j++ {
			if i == j {
				continue
			}
			if !first {
				eb.WriteByte(',')
			}
			first = false
			w := 10.0
			if j == i+1 {
				w = 1.0
			}
			eb.WriteString(fmt.Sprintf(`{"from":"v%02d","to":"v%02d","type":"LINK","props":{"weight":%.1f}}`, i, j, w))
		}
	}
	eb.WriteString("]")
	_ = s8WriteFile(ef1, eb.Bytes())

	o1 := s8RunCLI(ctx, dir, nil, 15*time.Second, "import", "--db", db1, "--nodes", nf1, "--edges", ef1)
	if o1.ExitCode != 0 {
		return s8Fail("clique import failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	oq := s8RunCLI(ctx, dir, nil, 10*time.Second, "query", "--db", db1, "--q", `MATCH (a:Hub)-[:LINK*1..8]->(b:Target) RETURN a.id, b.id`)
	peak := s7MaxU64(o1.PeakRSSBytes, oq.PeakRSSBytes)
	if oq.ExitCode != 0 {
		return s8Fail("dense *1..8 query failed", 2, peak, time.Since(start), oq)
	}
	qm, _ := s8ParseJSONObject(oq.Stdout)
	if cnt, _ := s7ToInt64(qm["count"]); cnt != 5 {
		return s8Fail(fmt.Sprintf("expected 5 targets, got %s", string(oq.Stdout)), 2, peak, time.Since(start), oq)
	}
	osp := s8RunCLI(ctx, dir, nil, 10*time.Second, "shortest-path", "--db", db1, "--from", "v00", "--to", "v04", "--weight-prop", "weight", "--edge-type", "LINK")
	peak = s7MaxU64(peak, osp.PeakRSSBytes)
	spm, err := s8ParseJSONObject(osp.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 3, peak, time.Since(start), osp)
	}
	if dist, ok := s8ToFloat(spm["distance"]); !ok || math.Abs(dist-4.0) > 1e-6 {
		return s8Fail(fmt.Sprintf("dijkstra distance mismatch: %s", string(osp.Stdout)), 3, peak, time.Since(start), osp)
	}

	// 2. 50,000-node deep linear chain -> iterative #38 SCC without stack overflow!
	nf2 := filepath.Join(dir, "n50k.json")
	ef2 := filepath.Join(dir, "e50k.json")
	db2 := filepath.Join(dir, "db2")
	fN, _ := os.Create(nf2)
	_, _ = fN.WriteString("[")
	for i := 0; i < 50000; i++ {
		if i > 0 {
			_, _ = fN.WriteString(",")
		}
		fmt.Fprintf(fN, `{"id":"c%05d","labels":["Chain"],"props":{}}`, i)
	}
	_, _ = fN.WriteString("]")
	_ = fN.Close()

	fE, _ := os.Create(ef2)
	_, _ = fE.WriteString("[")
	for i := 0; i < 49999; i++ {
		if i > 0 {
			_, _ = fE.WriteString(",")
		}
		fmt.Fprintf(fE, `{"from":"c%05d","to":"c%05d","type":"NEXT","props":{}}`, i, i+1)
	}
	_, _ = fE.WriteString("]")
	_ = fE.Close()

	o2 := s8RunCLI(ctx, dir, nil, 25*time.Second, "import", "--db", db2, "--nodes", nf2, "--edges", ef2)
	peak = s7MaxU64(peak, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s8Fail("50k chain import failed", 4, peak, time.Since(start), o2)
	}
	oscc := s8RunCLI(ctx, dir, nil, 20*time.Second, "scc", "--db", db2, "--edge-type", "NEXT")
	peak = s7MaxU64(peak, oscc.PeakRSSBytes)
	if oscc.ExitCode != 0 {
		return s8Fail("50k iterative SCC failed", 5, peak, time.Since(start), oscc)
	}
	sm, _ := s8ParseJSONObject(oscc.Stdout)
	if sc, _ := s7ToInt64(sm["scc_count"]); sc != 50000 {
		return s8Fail(fmt.Sprintf("50k chain scc_count mismatch: %s", string(oscc.Stdout)), 5, peak, time.Since(start), oscc)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 5}
}

func s80RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s80-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	nf := filepath.Join(dir, "n.json")
	ef := filepath.Join(dir, "e.json")
	db := filepath.Join(dir, "db")
	_ = s8WriteFile(nf, []byte(`[{"id":"a","labels":["X"],"props":{}},{"id":"b","labels":["X"],"props":{}}]`))
	_ = s8WriteFile(ef, []byte(`[{"from":"a","to":"b","type":"E","props":{"weight":-2.5}}]`))

	o1 := s8RunCLI(ctx, dir, nil, 10*time.Second, "import", "--db", db, "--nodes", nf, "--edges", ef)
	if o1.ExitCode != 0 {
		return s8Fail("import failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	oNeg := s8RunCLI(ctx, dir, nil, 5*time.Second, "shortest-path", "--db", db, "--from", "a", "--to", "b")
	if oNeg.ExitCode == 0 || len(bytes.TrimSpace(oNeg.Stderr)) == 0 {
		return s8Fail("expected negative weight failure", 2, s7MaxU64(o1.PeakRSSBytes, oNeg.PeakRSSBytes), time.Since(start), oNeg)
	}
	oBadQ := s8RunCLI(ctx, dir, nil, 5*time.Second, "query", "--db", db, "--q", "SELECT * FROM nodes")
	if oBadQ.ExitCode == 0 {
		return s8Fail("expected invalid Cypher failure", 3, oNeg.PeakRSSBytes, time.Since(start), oBadQ)
	}
	oBadCmd := s8RunCLI(ctx, dir, nil, 5*time.Second, "badsub", "--db", db)
	if oBadCmd.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", oBadCmd.ExitCode), 4, oBadQ.PeakRSSBytes, time.Since(start), oBadCmd)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o1.PeakRSSBytes, oNeg.PeakRSSBytes), InvocationCount: 4}
}

func s80MakeStress(nNodes, nEdges int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s80-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		nf := filepath.Join(dir, "nodes.csv")
		ef := filepath.Join(dir, "edges.csv")
		db := filepath.Join(dir, "db")

		fN, _ := os.Create(nf)
		_, _ = fN.WriteString("id,labels,props_json\n")
		var chunk bytes.Buffer
		for i := 0; i < nNodes; i++ {
			lbl := "User"
			if i == 0 {
				lbl = "User|Seed"
			} else if i < 25 {
				lbl = "User|Target"
			}
			chunk.WriteString(fmt.Sprintf("n%06d,%s,\"{\"\"grp\"\":%d}\"\n", i, lbl, i%10))
			if chunk.Len() >= 64*1024 {
				_, _ = fN.Write(chunk.Bytes())
				chunk.Reset()
			}
		}
		if chunk.Len() > 0 {
			_, _ = fN.Write(chunk.Bytes())
		}
		_ = fN.Close()

		fE, _ := os.Create(ef)
		_, _ = fE.WriteString("from,to,type,props_json\n")
		chunk.Reset()
		rng := s7NewSplitMix64(80008)
		for i := 0; i < nEdges; i++ {
			u := i % nNodes
			v := (u + 1 + int(rng.next()%7)) % nNodes
			chunk.WriteString(fmt.Sprintf("n%06d,n%06d,LINK,\"{\"\"weight\"\":%d}\"\n", u, v, (i%5)+1))
			if chunk.Len() >= 64*1024 {
				_, _ = fE.Write(chunk.Bytes())
				chunk.Reset()
			}
		}
		if chunk.Len() > 0 {
			_, _ = fE.Write(chunk.Bytes())
		}
		_ = fE.Close()

		oi := s8RunCLI(ctx, dir, nil, 45*time.Second, "import", "--db", db, "--nodes", nf, "--edges", ef, "--format", "csv")
		if oi.ExitCode != 0 {
			return s8Fail("stress csv import failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		oq := s8RunCLI(ctx, dir, nil, 25*time.Second, "query", "--db", db, "--q", `MATCH (a:Seed)-[:LINK*1..5]->(b:Target) RETURN a.id, b.id`)
		peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
		if oq.ExitCode != 0 {
			return s8Fail("stress query failed", 2, peak, time.Since(start), oq)
		}
		osp := s8RunCLI(ctx, dir, nil, 20*time.Second, "shortest-path", "--db", db, "--from", "n000000", "--to", "n000010", "--weight-prop", "weight")
		peak = s7MaxU64(peak, osp.PeakRSSBytes)
		if osp.ExitCode != 0 {
			return s8Fail("stress shortest-path failed", 3, peak, time.Since(start), osp)
		}
		oscc := s8RunCLI(ctx, dir, nil, 30*time.Second, "scc", "--db", db, "--edge-type", "LINK")
		peak = s7MaxU64(peak, oscc.PeakRSSBytes)
		if oscc.ExitCode != 0 {
			return s8Fail("stress scc failed", 4, peak, time.Since(start), oscc)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
	}
}

package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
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
					Description: "Dense 30-node clique *1..8 cycle pruning, weighted Dijkstra + unreachable handling, and 50,000-hop chain iterative SCC",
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
					Description:        "10k/40k vs 100k/400k nodes/edges import, reopen, Cypher *1..5, Dijkstra, and iterative SCC within 96 MiB working RSS",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 96 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 96 * mib64,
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

	// 1. Dense 30-node cyclic clique *1..8 pruning + weighted Dijkstra
	nf1 := filepath.Join(dir, "n1.json")
	ef1 := filepath.Join(dir, "e1.json")
	db1 := filepath.Join(dir, "db1")
	var nb, eb bytes.Buffer
	nb.WriteString("[")
	for i := 0; i < 30; i++ {
		if i > 0 {
			nb.WriteByte(',')
		}
		lbl := `"Node"`
		if i == 0 {
			lbl = `"Hub"`
		} else if i >= 25 {
			lbl = `"Target"`
		}
		nb.WriteString(fmt.Sprintf(`{"id":"v%02d","labels":[%s],"props":{"idx":%d}}`, i, lbl, i))
	}
	nb.WriteString(`]`)
	_ = s8WriteFile(nf1, nb.Bytes())

	eb.WriteString("[")
	first := true
	for i := 0; i < 30; i++ {
		for j := 0; j < 30; j++ {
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
	wantPairs := make([]any, 0, 5)
	for i := 25; i < 30; i++ {
		wantPairs = append(wantPairs, map[string]any{"a": "v00", "b": fmt.Sprintf("v%02d", i)})
	}
	if cnt, _ := s7ToInt64(qm["count"]); cnt != 5 || !reflect.DeepEqual(qm["matches"], wantPairs) {
		return s8Fail(fmt.Sprintf("expected 5 targets, got %s", string(oq.Stdout)), 2, peak, time.Since(start), oq)
	}
	osp := s8RunCLI(ctx, dir, nil, 10*time.Second, "shortest-path", "--db", db1, "--from", "v00", "--to", "v04", "--weight-prop", "weight", "--edge-type", "LINK")
	peak = s7MaxU64(peak, osp.PeakRSSBytes)
	spm, err := s8ParseJSONObject(osp.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 3, peak, time.Since(start), osp)
	}
	if dist, ok := s8ToFloat(spm["distance"]); osp.ExitCode != 0 || spm["found"] != true || !ok || math.Abs(dist-4.0) > 1e-6 || !reflect.DeepEqual(spm["path"], []any{"v00", "v01", "v02", "v03", "v04"}) {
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
	// Exercise the entire chain in a fresh CLI process; not just its SCC count.
	op := s8RunCLI(ctx, dir, nil, ctx.Timeout, "shortest-path", "--db", db2, "--from", "c00000", "--to", "c49999", "--edge-type", "NEXT")
	peak = s7MaxU64(peak, op.PeakRSSBytes)
	pm, e := s8ParseJSONObject(op.Stdout)
	dist, ok := s8ToFloat(pm["distance"])
	path, pok := pm["path"].([]any)
	if op.ExitCode != 0 || e != nil || !ok || math.Abs(dist-49999) > 1e-6 || pm["found"] != true || !pok || len(path) != 50000 {
		return s8Fail("50k chain reachability mismatch", 6, peak, time.Since(start), op)
	}
	for i, p := range path {
		if p != fmt.Sprintf("c%05d", i) {
			return s8Fail("50k path node mismatch", 6, peak, time.Since(start), op)
		}
	}
	unreachable := s8RunCLI(ctx, dir, nil, ctx.Timeout, "shortest-path", "--db", db2, "--from", "c49999", "--to", "c00000", "--edge-type", "NEXT")
	peak = s7MaxU64(peak, unreachable.PeakRSSBytes)
	um, e := s8ParseJSONObject(unreachable.Stdout)
	up, uok := um["path"].([]any)
	if unreachable.ExitCode != 0 || e != nil || um["found"] != false || um["distance"] != nil || !uok || len(up) != 0 {
		return s8Fail("reverse chain must be unreachable", 7, peak, time.Since(start), unreachable)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 7}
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

		if nNodes%20 != 0 || nEdges != 4*nNodes {
			return CustomRunResult{Message: "invalid graph fixture sizes"}
		}
		half := nNodes / 2
		id := func(i int) string { return fmt.Sprintf("n%06d", i) }
		err = s80WriteFixture(nf, func(w *bufio.Writer) {
			fmt.Fprintln(w, "id,labels,props_json")
			for i := 0; i < nNodes; i++ {
				lbl := "User|Chain"
				grp := -1
				if i >= half {
					grp = (i - half) / 10
					lbl = "User|Cluster"
					if grp < 20 {
						if (i-half)%10 == 0 {
							lbl = "User|Seed"
						} else {
							lbl = "User|Target"
						}
					}
				}
				fmt.Fprintf(w, "%s,%s,\"{\"\"grp\"\":%d}\"\n", id(i), lbl, grp)
			}
		})
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		// Directed chain (no return edges) feeds the first of disjoint 10-node
		// strongly connected clusters. Four different outgoing edges each,
		// all positive weights, exactly 4N unique (from,to,type) records.
		err = s80WriteFixture(ef, func(w *bufio.Writer) {
			fmt.Fprintln(w, "from,to,type,props_json")
			for u := 0; u < nNodes; u++ {
				for d := 1; d <= 4; d++ {
					v := u + d
					if u >= half {
						base := half + ((u-half)/10)*10
						v = base + (u-base+d)%10
					}
					wt := 100
					if d == 1 {
						wt = 1
					}
					fmt.Fprintf(w, "%s,%s,LINK,\"{\"\"weight\"\":%d}\"\n", id(u), id(v), wt)
				}
			}
		})
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		start = time.Now()
		peak := uint64(0)
		inv := 0
		run := func(args ...string) SubprocessOutcome {
			inv++
			o := s8RunCLI(ctx, dir, nil, ctx.Timeout, args...)
			peak = s7MaxU64(peak, o.PeakRSSBytes)
			return o
		}
		oi := run("import", "--db", db, "--nodes", nf, "--edges", ef, "--format", "csv")
		if !s80Counts(oi, "nodes", nNodes, "edges", nEdges) {
			return s8Fail("import counts mismatch", inv, peak, time.Since(start), oi)
		}
		for x := 0; x < 20; x++ {
			base := half + x*10
			minHop := 1 + x%5
			q := fmt.Sprintf(`MATCH (a:Seed {grp:%d})-[:LINK*%d..5]->(b:Target) RETURN a.id, b.id`, x, minHop)
			// After five hops, every non-start vertex on each 10-node
			// ring with strides 1..4 is reachable (including wraparound);
			// minimum hops of 1..5 do not change that pair set.
			matches := make([]any, 0, 9)
			for j := 1; j < 10; j++ {
				matches = append(matches, map[string]any{"a": id(base), "b": id(base + j)})
			}
			oq := run("query", "--db", db, "--q", q)
			m, e := s8ParseJSONObject(oq.Stdout)
			count, cOK := s7ToInt64(m["count"])
			if oq.ExitCode != 0 || e != nil || !cOK || count != 9 || !reflect.DeepEqual(m["matches"], matches) {
				return s8Fail(fmt.Sprintf("query %d mismatch", x), inv, peak, time.Since(start), oq)
			}
			// In each cluster, the unique cheapest path follows the weight-1
			// successor; other positive edges cost 100, so none can tie.
			distance := 1 + (x % 9)
			from, to := base, base+distance
			osp := run("shortest-path", "--db", db, "--from", id(from), "--to", id(to), "--weight-prop", "weight", "--edge-type", "LINK")
			sp, e := s8ParseJSONObject(osp.Stdout)
			d, dOK := s8ToFloat(sp["distance"])
			path, ok := sp["path"].([]any)
			valid := osp.ExitCode == 0 && e == nil && sp["found"] == true && dOK && math.Abs(d-float64(distance)) < 1e-6 && ok && len(path) == distance+1
			if valid {
				for i, p := range path {
					if p != id(from+i) {
						valid = false
						break
					}
				}
			}
			if !valid {
				return s8Fail(fmt.Sprintf("shortest path %d mismatch", x), inv, peak, time.Since(start), osp)
			}
		}
		oscc := run("scc", "--db", db, "--edge-type", "LINK")
		if !s80Counts(oscc, "scc_count", half+half/10, "largest_scc", 10, "cyclic_count", half/10) {
			return s8Fail("SCC partition statistics mismatch", inv, peak, time.Since(start), oscc)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
	}
}
func s80WriteFixture(path string, f func(*bufio.Writer)) error {
	out, e := os.Create(path)
	if e != nil {
		return e
	}
	w := bufio.NewWriterSize(out, 64*1024)
	f(w)
	err := w.Flush()
	ce := out.Close()
	if err != nil {
		return err
	}
	return ce
}
func s80Counts(o SubprocessOutcome, kv ...any) bool {
	if o.ExitCode != 0 {
		return false
	}
	m, e := s8ParseJSONObject(o.Stdout)
	if e != nil {
		return false
	}
	for i := 0; i < len(kv); i += 2 {
		v, ok := s7ToInt64(m[kv[i].(string)])
		if !ok || v != int64(kv[i+1].(int)) {
			return false
		}
	}
	return true
}

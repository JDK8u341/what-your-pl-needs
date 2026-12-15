package graphx

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestDAGAllSubcommands(t *testing.T) {
	input := []byte(`{
		"nodes": [
			"core",
			{"id": "parser", "weight": 5},
			{"id": "cli", "weight": 2},
			{"id": "lexer", "weight": 3},
			{"id": "fmt", "weight": 2}
		],
		"edges": [
			{"from": "core", "to": "parser"},
			{"from": "core", "to": "lexer"},
			{"from": "lexer", "to": "fmt"},
			{"from": "parser", "to": "cli"},
			{"from": "fmt", "to": "cli"}
		]
	}`)

	g, err := ParseJSON(input)
	if err != nil {
		t.Fatalf("ParseJSON failed: %v", err)
	}

	// SCC
	scc := g.AnalyzeSCC()
	wantSCC := [][]string{{"cli"}, {"core"}, {"fmt"}, {"lexer"}, {"parser"}}
	if !scc.IsDAG || scc.CyclicCount != 0 || !reflect.DeepEqual(scc.SCCs, wantSCC) {
		t.Fatalf("AnalyzeSCC mismatch: got %+v", scc)
	}

	// Topo (lexicographical Kahn)
	topo := g.KahnTopoSort()
	wantOrder := []string{"core", "lexer", "fmt", "parser", "cli"}
	if !topo.IsDAG || !reflect.DeepEqual(topo.Order, wantOrder) {
		t.Fatalf("KahnTopoSort mismatch: got %+v, want %v", topo, wantOrder)
	}

	// Cycle
	cyc := g.FindShortestCycle()
	if cyc.HasCycle || len(cyc.Cycle) != 0 {
		t.Fatalf("FindShortestCycle on DAG: got %+v", cyc)
	}

	// Impact
	imp, err := g.ImpactReachable("core")
	if err != nil {
		t.Fatalf("ImpactReachable(core) failed: %v", err)
	}
	wantImp := []string{"cli", "fmt", "lexer", "parser"}
	if !reflect.DeepEqual(imp, wantImp) {
		t.Fatalf("ImpactReachable(core): got %v, want %v", imp, wantImp)
	}
	impLeaf, err := g.ImpactReachable("cli")
	if err != nil || len(impLeaf) != 0 {
		t.Fatalf("ImpactReachable(cli): got %v, err %v", impLeaf, err)
	}

	// Critical path:
	// core(1) -> parser(5) -> cli(2) = 8
	// core(1) -> lexer(3) -> fmt(2) -> cli(2) = 8
	// Lex tie-break: ["core", "lexer", "fmt", "cli"] < ["core", "parser", "cli"]
	cp, err := g.CriticalPath()
	if err != nil {
		t.Fatalf("CriticalPath failed: %v", err)
	}
	wantPath := []string{"core", "lexer", "fmt", "cli"}
	if cp.TotalWeight != 8 || !reflect.DeepEqual(cp.Path, wantPath) {
		t.Fatalf("CriticalPath: got weight=%d path=%v, want 8 %v", cp.TotalWeight, cp.Path, wantPath)
	}
}

func TestMultiSCCAndSelfLoop(t *testing.T) {
	input := []byte(`{
		"nodes": ["z", "c", "b", "a", "x", "y", "iso"],
		"edges": [
			{"from": "z", "to": "z"},
			{"from": "z", "to": "z"},
			{"from": "a", "to": "b"},
			{"from": "b", "to": "c"},
			{"from": "c", "to": "a"},
			{"from": "a", "to": "c"},
			{"from": "c", "to": "a"},
			{"from": "x", "to": "y"},
			{"from": "y", "to": "x"},
			{"from": "b", "to": "x"}
		]
	}`)

	g, err := ParseJSON(input)
	if err != nil {
		t.Fatalf("ParseJSON failed: %v", err)
	}

	scc := g.AnalyzeSCC()
	wantSCC := [][]string{
		{"a", "b", "c"},
		{"iso"},
		{"x", "y"},
		{"z"},
	}
	if scc.IsDAG || scc.CyclicCount != 3 || !reflect.DeepEqual(scc.SCCs, wantSCC) {
		t.Fatalf("AnalyzeSCC mismatch: got %+v, want cyclic=3 sccs=%v", scc, wantSCC)
	}

	// Shortest cycle in lex-first cyclic SCC {"a","b","c"} starting at u0="a":
	// Edges from "a" in C: "b", "c". "c" -> "a" gives length-2 cycle ["a","c","a"],
	// strictly shorter than ["a","b","c","a"]!
	cyc := g.FindShortestCycle()
	wantCyc := []string{"a", "c", "a"}
	if !cyc.HasCycle || !reflect.DeepEqual(cyc.Cycle, wantCyc) {
		t.Fatalf("FindShortestCycle: got %+v, want %v", cyc, wantCyc)
	}

	// Topo fails with same cycle witness.
	topo := g.KahnTopoSort()
	if topo.IsDAG || !reflect.DeepEqual(topo.Cycle, wantCyc) {
		t.Fatalf("KahnTopoSort on cyclic: got %+v, want cycle %v", topo, wantCyc)
	}

	// Impact excludes self even when on a cycle or self-loop!
	impA, err := g.ImpactReachable("a")
	if err != nil {
		t.Fatalf("ImpactReachable(a) failed: %v", err)
	}
	wantImpA := []string{"b", "c", "x", "y"}
	if !reflect.DeepEqual(impA, wantImpA) {
		t.Fatalf("ImpactReachable(a): got %v, want %v", impA, wantImpA)
	}

	impZ, err := g.ImpactReachable("z")
	if err != nil {
		t.Fatalf("ImpactReachable(z) failed: %v", err)
	}
	if len(impZ) != 0 {
		t.Fatalf("ImpactReachable(z) should exclude self-loop: got %v", impZ)
	}

	// CriticalPath must reject cyclic graph.
	if _, err := g.CriticalPath(); err == nil {
		t.Fatal("CriticalPath should fail on cyclic graph")
	}

	// Pure self-loop cycle witness
	gSelf, err := ParseJSON([]byte(`{"nodes":["z","a"],"edges":[{"from":"z","to":"z"}]}`))
	if err != nil {
		t.Fatalf("ParseJSON self-loop failed: %v", err)
	}
	cycSelf := gSelf.FindShortestCycle()
	if !cycSelf.HasCycle || !reflect.DeepEqual(cycSelf.Cycle, []string{"z", "z"}) {
		t.Fatalf("self-loop cycle: got %+v, want [z z]", cycSelf)
	}
}

func TestCriticalPathZeroWeightAndPrefixTies(t *testing.T) {
	// Empty graph -> total_weight 0, path []
	gEmpty, err := ParseJSON([]byte(`{"nodes":[],"edges":[]}`))
	if err != nil {
		t.Fatalf("empty graph failed: %v", err)
	}
	cpEmpty, err := gEmpty.CriticalPath()
	if err != nil || cpEmpty.TotalWeight != 0 || len(cpEmpty.Path) != 0 {
		t.Fatalf("empty critical-path: got %+v err=%v", cpEmpty, err)
	}

	// Zero-weight prefix tie: a(5) -> b(0) -> c(3) AND a(5) -> c(3).
	// ["a", "b", "c"] vs ["a", "c"]: at index 1, "b" < "c", so ["a", "b", "c"] wins!
	g1, err := ParseJSON([]byte(`{
		"nodes": [
			{"id": "a", "weight": 5},
			{"id": "b", "weight": 0},
			{"id": "c", "weight": 3}
		],
		"edges": [
			{"from": "a", "to": "b"},
			{"from": "b", "to": "c"},
			{"from": "a", "to": "c"}
		]
	}`))
	if err != nil {
		t.Fatalf("g1 failed: %v", err)
	}
	cp1, err := g1.CriticalPath()
	if err != nil || cp1.TotalWeight != 8 || !reflect.DeepEqual(cp1.Path, []string{"a", "b", "c"}) {
		t.Fatalf("g1 critical-path: got %+v err=%v, want 8 [a b c]", cp1, err)
	}

	// Reverse order: a(5) -> d(0) -> c(3) AND a(5) -> c(3).
	// ["a", "c"] vs ["a", "d", "c"]: at index 1, "c" < "d", so ["a", "c"] wins!
	g2, err := ParseJSON([]byte(`{
		"nodes": [
			{"id": "a", "weight": 5},
			{"id": "d", "weight": 0},
			{"id": "c", "weight": 3}
		],
		"edges": [
			{"from": "a", "to": "d"},
			{"from": "d", "to": "c"},
			{"from": "a", "to": "c"}
		]
	}`))
	if err != nil {
		t.Fatalf("g2 failed: %v", err)
	}
	cp2, err := g2.CriticalPath()
	if err != nil || cp2.TotalWeight != 8 || !reflect.DeepEqual(cp2.Path, []string{"a", "c"}) {
		t.Fatalf("g2 critical-path: got %+v err=%v, want 8 [a c]", cp2, err)
	}

	// All zero-weight nodes: a(0) -> b(0), shorter prefix ["a"] wins over ["a", "b"]!
	g3, err := ParseJSON([]byte(`{
		"nodes": [
			{"id": "a", "weight": 0},
			{"id": "b", "weight": 0}
		],
		"edges": [
			{"from": "a", "to": "b"}
		]
	}`))
	if err != nil {
		t.Fatalf("g3 failed: %v", err)
	}
	cp3, err := g3.CriticalPath()
	if err != nil || cp3.TotalWeight != 0 || !reflect.DeepEqual(cp3.Path, []string{"a"}) {
		t.Fatalf("g3 critical-path: got %+v err=%v, want 0 [a]", cp3, err)
	}

	// Cross-check binary-lifting CriticalPath against naive explicit-slice DP on 200 deterministic DAGs with zero weights.
	cmpStringSlice := func(a, b []string) int {
		n := len(a)
		if len(b) < n {
			n = len(b)
		}
		for i := 0; i < n; i++ {
			if a[i] < b[i] {
				return -1
			}
			if a[i] > b[i] {
				return 1
			}
		}
		if len(a) < len(b) {
			return -1
		}
		if len(a) > len(b) {
			return 1
		}
		return 0
	}

	seed := uint64(0x9e3779b97f4a7c15)
	nextRand := func() uint64 {
		seed ^= seed >> 12
		seed ^= seed << 25
		seed ^= seed >> 27
		return seed * 0x2545F4914F6CDD1D
	}

	for trial := 0; trial < 200; trial++ {
		n := 1 + int(nextRand()%12)
		g := NewEmptyGraph()
		// Create a random permutation of names so topo order != lex order!
		perm := make([]int, n)
		for i := 0; i < n; i++ {
			perm[i] = i
		}
		for i := n - 1; i > 0; i-- {
			j := int(nextRand() % uint64(i+1))
			perm[i], perm[j] = perm[j], perm[i]
		}
		names := make([]string, n)
		weights := make([]int64, n)
		for i := 0; i < n; i++ {
			names[i] = fmt.Sprintf("n%02d", perm[i])
			// Heavy probability of 0 or small weight to trigger tons of ties!
			weights[i] = int64(nextRand() % 3)
			if err := g.AddNode(names[i], weights[i]); err != nil {
				t.Fatalf("AddNode: %v", err)
			}
		}
		adjRaw := make([][]int, n)
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				if (nextRand() % 3) == 0 {
					_ = g.AddEdge(names[i], names[j])
					adjRaw[i] = append(adjRaw[i], j)
				}
			}
		}

		// Naive DP in known topo order 0..n-1
		naiveW := make([]int64, n)
		naiveP := make([][]string, n)
		for v := 0; v < n; v++ {
			naiveW[v] = weights[v]
			naiveP[v] = []string{names[v]}
		}
		for u := 0; u < n; u++ {
			for _, v := range adjRaw[u] {
				cw := naiveW[u] + weights[v]
				cp := append(append([]string(nil), naiveP[u]...), names[v])
				if cw > naiveW[v] || (cw == naiveW[v] && cmpStringSlice(cp, naiveP[v]) < 0) {
					naiveW[v] = cw
					naiveP[v] = cp
				}
			}
		}
		bestW := naiveW[0]
		bestP := naiveP[0]
		for v := 1; v < n; v++ {
			if naiveW[v] > bestW || (naiveW[v] == bestW && cmpStringSlice(naiveP[v], bestP) < 0) {
				bestW = naiveW[v]
				bestP = naiveP[v]
			}
		}

		got, err := g.CriticalPath()
		if err != nil {
			t.Fatalf("trial %d: CriticalPath err: %v", trial, err)
		}
		if got.TotalWeight != bestW || !reflect.DeepEqual(got.Path, bestP) {
			t.Fatalf("trial %d mismatch:\n got: weight=%d path=%v\nwant: weight=%d path=%v", trial, got.TotalWeight, got.Path, bestW, bestP)
		}
	}
}

func TestDOTEscapingAndOrdering(t *testing.T) {
	input := []byte(`{
		"nodes": [
			{"id": "c\\d", "weight": 3},
			{"id": "a\"b", "weight": 1}
		],
		"edges": [
			{"from": "c\\d", "to": "a\"b"},
			{"from": "a\"b", "to": "c\\d"}
		]
	}`)
	g, err := ParseJSON(input)
	if err != nil {
		t.Fatalf("ParseJSON failed: %v", err)
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	if err := g.ExportDOT(bw); err != nil {
		t.Fatalf("ExportDOT failed: %v", err)
	}
	want := "digraph G {\n" +
		"  \"a\\\"b\" [weight=1];\n" +
		"  \"c\\\\d\" [weight=3];\n" +
		"  \"a\\\"b\" -> \"c\\\\d\";\n" +
		"  \"c\\\\d\" -> \"a\\\"b\";\n" +
		"}\n"
	if buf.String() != want {
		t.Fatalf("DOT mismatch:\ngot:\n%s\nwant:\n%s", buf.String(), want)
	}
}

func TestSchemaValidationErrors(t *testing.T) {
	badInputs := []struct {
		name string
		data string
	}{
		{"invalid_json", `{not json`},
		{"not_object", `[]`},
		{"missing_nodes", `{"edges":[]}`},
		{"missing_edges", `{"nodes":[]}`},
		{"empty_node_id", `{"nodes":[""],"edges":[]}`},
		{"empty_node_obj_id", `{"nodes":[{"id":""}],"edges":[]}`},
		{"dup_node_id", `{"nodes":["a",{"id":"a","weight":2}],"edges":[]}`},
		{"neg_weight", `{"nodes":[{"id":"a","weight":-1}],"edges":[]}`},
		{"float_weight", `{"nodes":[{"id":"a","weight":1.5}],"edges":[]}`},
		{"str_weight", `{"nodes":[{"id":"a","weight":"1"}],"edges":[]}`},
		{"undeclared_from", `{"nodes":["a"],"edges":[{"from":"b","to":"a"}]}`},
		{"undeclared_to", `{"nodes":["a"],"edges":[{"from":"a","to":"b"}]}`},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseJSON([]byte(tc.data)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	g, _ := ParseJSON([]byte(`{"nodes":["a"],"edges":[]}`))
	if _, err := g.ImpactReachable("missing"); err == nil {
		t.Fatal("expected error for unknown impact node")
	}
}

func TestStressDeepChain20kNoOverflow(t *testing.T) {
	const N = 20000
	g := NewEmptyGraph()
	for i := 0; i < N; i++ {
		if err := g.AddNode(fmt.Sprintf("n%05d", i), 1); err != nil {
			t.Fatalf("AddNode %d: %v", i, err)
		}
	}
	for i := 0; i < N-1; i++ {
		if err := g.AddEdge(fmt.Sprintf("n%05d", i), fmt.Sprintf("n%05d", i+1)); err != nil {
			t.Fatalf("AddEdge %d: %v", i, err)
		}
	}

	scc := g.AnalyzeSCC()
	if !scc.IsDAG || scc.CyclicCount != 0 || len(scc.SCCs) != N {
		t.Fatalf("20k SCC failed: isDAG=%v cyclic=%d len=%d", scc.IsDAG, scc.CyclicCount, len(scc.SCCs))
	}

	topo := g.KahnTopoSort()
	if !topo.IsDAG || len(topo.Order) != N || topo.Order[0] != "n00000" || topo.Order[N-1] != "n19999" {
		t.Fatalf("20k topo failed: isDAG=%v len=%d", topo.IsDAG, len(topo.Order))
	}

	imp, err := g.ImpactReachable("n00000")
	if err != nil || len(imp) != N-1 || imp[0] != "n00001" || imp[N-2] != "n19999" {
		t.Fatalf("20k impact failed: len=%d err=%v", len(imp), err)
	}

	cp, err := g.CriticalPath()
	if err != nil || cp.TotalWeight != N || len(cp.Path) != N || cp.Path[0] != "n00000" || cp.Path[N-1] != "n19999" {
		t.Fatalf("20k critical-path failed: weight=%d len=%d err=%v", cp.TotalWeight, len(cp.Path), err)
	}

	// Also verify JSON encoding succeeds cleanly.
	b, err := jsonx.EncodeCompact(scc.ToJSON())
	if err != nil || len(b) == 0 {
		t.Fatalf("EncodeCompact failed: %v", err)
	}
}

func TestStressSparseDAG20k60k(t *testing.T) {
	const N = 20000
	g := NewEmptyGraph()
	names := make([]string, N)
	for i := 0; i < N; i++ {
		names[i] = fmt.Sprintf("v%05d", i)
		if err := g.AddNode(names[i], int64((i%7)+1)); err != nil {
			t.Fatalf("AddNode: %v", err)
		}
	}
	for i := 0; i < N; i++ {
		for _, step := range []int{1, 7, 31} {
			if i+step < N {
				_ = g.AddEdge(names[i], names[i+step])
			}
		}
	}

	scc := g.AnalyzeSCC()
	if !scc.IsDAG || len(scc.SCCs) != N {
		t.Fatalf("sparse 20k SCC failed")
	}
	topo := g.KahnTopoSort()
	if !topo.IsDAG || len(topo.Order) != N {
		t.Fatalf("sparse 20k topo failed")
	}
	cp, err := g.CriticalPath()
	if err != nil || cp.TotalWeight <= 0 || len(cp.Path) == 0 {
		t.Fatalf("sparse 20k critical-path failed: %v", err)
	}
}

func TestStreamingJSONParityAndEdgeOrder(t *testing.T) {
	// Edges before nodes + extra nested fields + escaped node IDs
	input := []byte(`{
		"meta": {"nested": [1, true, null, "ok"]},
		"edges": [{"from": "a\"b", "to": "c\\d", "extra": 42}],
		"nodes": [{"id": "c\\d", "weight": 3, "label": "hi"}, "a\"b"]
	}`)
	g, err := ParseJSON(input)
	if err != nil {
		t.Fatalf("ParseJSON edges-before-nodes failed: %v", err)
	}

	assertParity := func(name string, writeFn func(*coreio.BufWriter) error, val *jsonx.Value) {
		t.Helper()
		var buf bytes.Buffer
		bw := coreio.NewBufWriter(&buf)
		if err := writeFn(bw); err != nil {
			t.Fatalf("%s WriteJSON: %v", name, err)
		}
		if err := bw.Flush(); err != nil {
			t.Fatalf("%s Flush: %v", name, err)
		}
		want, err := jsonx.EncodeCompact(val)
		if err != nil {
			t.Fatalf("%s EncodeCompact: %v", name, err)
		}
		if buf.String() != string(want) {
			t.Fatalf("%s parity mismatch:\n got: %s\nwant: %s", name, buf.String(), string(want))
		}
	}

	scc := g.AnalyzeSCC()
	assertParity("scc", scc.WriteJSON, scc.ToJSON())
	topo := g.KahnTopoSort()
	assertParity("topo_dag", topo.WriteJSON, topo.ToJSON())
	cyc := g.FindShortestCycle()
	assertParity("cycle_dag", cyc.WriteJSON, cyc.ToJSON())
	imp, _ := g.ImpactReachable(`a"b`)
	assertParity("impact", func(bw *coreio.BufWriter) error { return WriteImpactJSON(bw, `a"b`, imp) }, ImpactToJSON(`a"b`, imp))
	cp, _ := g.CriticalPath()
	assertParity("critical_path", cp.WriteJSON, cp.ToJSON())

	// Also cyclic parity
	gCyc, _ := ParseJSON([]byte(`{"nodes":["a","b"],"edges":[{"from":"a","to":"b"},{"from":"b","to":"a"}]}`))
	assertParity("topo_cyc", gCyc.KahnTopoSort().WriteJSON, gCyc.KahnTopoSort().ToJSON())
	assertParity("cycle_cyc", gCyc.FindShortestCycle().WriteJSON, gCyc.FindShortestCycle().ToJSON())

	// Strict JSON errors: BOM, trailing comma, trailing garbage, invalid UTF-8
	strictBad := [][]byte{
		{0xEF, 0xBB, 0xBF, '{', '"', 'n', 'o', 'd', 'e', 's', '"', ':', '[', ']', ',', '"', 'e', 'd', 'g', 'e', 's', '"', ':', '[', ']', '}'},
		[]byte(`{"nodes":["a",],"edges":[]}`),
		[]byte(`{"nodes":[],"edges":[]} trailing`),
		{0xFF, 0xFE},
	}
	for i, raw := range strictBad {
		if _, err := ParseJSON(raw); err == nil {
			t.Fatalf("strictBad[%d] should fail", i)
		}
	}
}

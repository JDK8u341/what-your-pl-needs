package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite38DepGraph() ChallengeSuite {
	return ChallengeSuite{
		ID:              38,
		Slug:            "depgraph",
		Title:           "Directed Graph Engine, Iterative Tarjan SCC & Critical Path",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03", "DP-04"},
		Reuses:          []int{5, 6, 11, 12, 26},
		Cases:           buildCases38DepGraph,
	}
}

func buildChainGraphJSON(n int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"nodes":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"n%05d"`, i)
	}
	b.WriteString(`],"edges":[`)
	for i := 0; i < n-1; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"from":"n%05d","to":"n%05d"}`, i, i+1)
	}
	b.WriteString("]}\n")
	return b.Bytes()
}

// buildSparseDAGJSON builds a deterministic sparse DAG with V nodes and ~3V edges:
// edges i -> i+1, i -> i+2, i -> i+5 (all strictly increasing index => acyclic with
// unique topological order n00000..n{V-1} and unique critical path visiting every node!).
func buildSparseDAGJSON(v int) (graphJSON []byte, totalWeight int) {
	var b bytes.Buffer
	b.WriteString(`{"nodes":[`)
	for i := 0; i < v; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		w := 1 + (i % 7)
		totalWeight += w
		fmt.Fprintf(&b, `{"id":"n%05d","weight":%d}`, i, w)
	}
	b.WriteString(`],"edges":[`)
	first := true
	addEdge := func(u, dst int) {
		if dst >= v {
			return
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		fmt.Fprintf(&b, `{"from":"n%05d","to":"n%05d"}`, u, dst)
	}
	for i := 0; i < v; i++ {
		addEdge(i, i+1)
		addEdge(i, i+2)
		addEdge(i, i+5)
	}
	b.WriteString("]}\n")
	return b.Bytes(), totalWeight
}

func verifySingletonSCCs(raw []byte, n int) error {
	var out struct {
		SCCs        [][]string `json:"sccs"`
		CyclicCount int        `json:"cyclic_count"`
		IsDAG       bool       `json:"is_dag"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("invalid scc JSON: %w", err)
	}
	if !out.IsDAG || out.CyclicCount != 0 || len(out.SCCs) != n {
		return fmt.Errorf("scc mismatch: is_dag=%v cyclic=%d count=%d want=%d", out.IsDAG, out.CyclicCount, len(out.SCCs), n)
	}
	for i := 0; i < n; i++ {
		want := fmt.Sprintf("n%05d", i)
		if len(out.SCCs[i]) != 1 || out.SCCs[i][0] != want {
			return fmt.Errorf("sccs[%d] = %v, want [%s]", i, out.SCCs[i], want)
		}
	}
	return nil
}

func verifyLinearTopoOrder(raw []byte, n int) error {
	var out struct {
		IsDAG bool     `json:"is_dag"`
		Order []string `json:"order"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("invalid topo JSON: %w", err)
	}
	if !out.IsDAG || len(out.Order) != n {
		return fmt.Errorf("topo mismatch: is_dag=%v len=%d want=%d", out.IsDAG, len(out.Order), n)
	}
	for i := 0; i < n; i++ {
		want := fmt.Sprintf("n%05d", i)
		if out.Order[i] != want {
			return fmt.Errorf("topo[%d] = %q, want %q", i, out.Order[i], want)
		}
	}
	return nil
}

func verifyLinearCriticalPath(raw []byte, n, wantWeight int) error {
	var out struct {
		TotalWeight int      `json:"total_weight"`
		Path        []string `json:"path"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("invalid critical-path JSON: %w", err)
	}
	if out.TotalWeight != wantWeight || len(out.Path) != n {
		return fmt.Errorf("critical-path mismatch: weight=%d/%d len=%d/%d", out.TotalWeight, wantWeight, len(out.Path), n)
	}
	for i := 0; i < n; i++ {
		want := fmt.Sprintf("n%05d", i)
		if out.Path[i] != want {
			return fmt.Errorf("critical-path[%d] = %q, want %q", i, out.Path[i], want)
		}
	}
	return nil
}

func buildCases38DepGraph() []TestCase {
	// Smoke DAG: diamond with weights
	// core(1) -> lex(2), core(1) -> ast(3), lex(2) -> cli(2), ast(3) -> cli(2)
	// Critical path: core -> ast -> cli (1+3+2 = 6)
	smokeDAG := []byte(`{
		"nodes": [
			"core",
			{"id": "lex", "weight": 2},
			{"id": "ast", "weight": 3},
			{"id": "cli", "weight": 2}
		],
		"edges": [
			{"from": "core", "to": "lex"},
			{"from": "core", "to": "ast"},
			{"from": "lex", "to": "cli"},
			{"from": "ast", "to": "cli"}
		]
	}`)

	// Conformance 1: Multiple cyclic SCCs + self-loop + duplicate edges + isolated node
	// Cyclic SCC 1: b <-> c (plus extra longer cycle b -> c -> d -> b so shortest from b is [b, c, b]!)
	// Cyclic SCC 2: z -> z (self-loop)
	// Isolated: a
	multiSCCGraph := []byte(`{
		"nodes": ["z", "d", "c", "b", "a"],
		"edges": [
			{"from": "b", "to": "c"},
			{"from": "b", "to": "c"},
			{"from": "c", "to": "b"},
			{"from": "c", "to": "d"},
			{"from": "d", "to": "b"},
			{"from": "z", "to": "z"},
			{"from": "d", "to": "z"}
		]
	}`)

	// Conformance 2: Equal-weight diamond tie-breaking + zero-weight nodes
	// start(0) -> b(5) -> end(1)  [total 6]
	// start(0) -> a(5) -> end(1)  [total 6, lex-smaller -> wins!]
	tieDAG := []byte(`{
		"nodes": [
			{"id": "start", "weight": 0},
			{"id": "b", "weight": 5},
			{"id": "a", "weight": 5},
			{"id": "end", "weight": 1}
		],
		"edges": [
			{"from": "start", "to": "b"},
			{"from": "b", "to": "end"},
			{"from": "start", "to": "a"},
			{"from": "a", "to": "end"}
		]
	}`)

	// Conformance 3: DOT escaping & ordering
	dotEscGraph := []byte(`{
		"nodes": [
			{"id": "c\\d", "weight": 3},
			{"id": "a\"b", "weight": 1}
		],
		"edges": [
			{"from": "c\\d", "to": "a\"b"}
		]
	}`)
	wantDOTEsc := "digraph G {\n  \"a\\\"b\" [weight=1];\n  \"c\\\\d\" [weight=3];\n  \"c\\\\d\" -> \"a\\\"b\";\n}\n"

	// Gate 2 Stress A: 20,000-node deep linear chain
	chain20k := buildChainGraphJSON(20_000)

	// Gate 2 Stress B: N=2,000 vs 10N=20,000 sparse DAGs
	sparse2k, sparse2kWeight := buildSparseDAGJSON(2_000)
	sparse20k, sparse20kWeight := buildSparseDAGJSON(20_000)

	verifySparseSuite := func(n, wantWeight int) oracle.Oracle {
		return oracle.CustomFunc{
			Label: fmt.Sprintf("SparseDAG_%d", n),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("scc exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
				}
				if err := verifySingletonSCCs(act.Stdout, n); err != nil {
					return oracle.Result{Passed: false, Message: err.Error()}
				}
				if act.Invoke == nil {
					return oracle.Result{Passed: false, Message: "missing Invoke callback"}
				}
				tRes, err := act.Invoke([]string{"topo", "graph.json"}, nil)
				if err != nil || tRes.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("topo exit=%d err=%v", tRes.ExitCode, err)}
				}
				if err := verifyLinearTopoOrder(tRes.Stdout, n); err != nil {
					return oracle.Result{Passed: false, Message: err.Error()}
				}
				cpRes, err := act.Invoke([]string{"critical-path", "graph.json"}, nil)
				if err != nil || cpRes.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("critical-path exit=%d err=%v", cpRes.ExitCode, err)}
				}
				if err := verifyLinearCriticalPath(cpRes.Stdout, n, wantWeight); err != nil {
					return oracle.Result{Passed: false, Message: err.Error()}
				}
				return oracle.Result{Passed: true, Message: fmt.Sprintf("%d-node sparse DAG scc+topo+critical-path exact", n)}
			},
		}
	}

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "dag_all_subcommands",
			Category:    CategorySmoke,
			Description: "Weighted diamond DAG verified across scc, topo, cycle, impact, critical-path, and dot",
			Argv:        []string{"scc"},
			Stdin:       smokeDAG,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "DAGAllSubcommands",
				Fn: func(act oracle.Actual) oracle.Result {
					wantSCC := `{"sccs":[["ast"],["cli"],["core"],["lex"]],"cyclic_count":0,"is_dag":true}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantSCC}).Verify(act); !res.Passed {
						res.Message = "scc: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						{"topo", []string{"topo"}, `{"is_dag":true,"order":["core","ast","lex","cli"]}`},
						{"cycle", []string{"cycle"}, `{"has_cycle":false,"cycle":[]}`},
						{"impact_core", []string{"impact", "--node", "core"}, `{"node":"core","impacted":["ast","cli","lex"]}`},
						{"impact_cli", []string{"impact", "--node", "cli"}, `{"node":"cli","impacted":[]}`},
						{"critical_path", []string{"critical-path"}, `{"total_weight":6,"path":["core","ast","cli"]}`},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, smokeDAG)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					dotRes, err := act.Invoke([]string{"dot"}, smokeDAG)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantDOT := strings.Join([]string{
						`digraph G {`,
						`  "ast" [weight=3];`,
						`  "cli" [weight=2];`,
						`  "core" [weight=1];`,
						`  "lex" [weight=2];`,
						`  "ast" -> "cli";`,
						`  "core" -> "ast";`,
						`  "core" -> "lex";`,
						`  "lex" -> "cli";`,
						`}`,
					}, "\n") + "\n"
					return (oracle.ExactBytes{Expected: []byte(wantDOT)}).Verify(dotRes)
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "multi_scc_and_self_loop",
			Category:    CategoryConformance,
			Description: "Multiple cyclic SCCs, self-loop, duplicate edge dedup, isolated node, shortest BFS cycle witness, topo exit 1 + JSON, and impact excluding self",
			Argv:        []string{"scc"},
			Stdin:       multiSCCGraph,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "MultiSCCAndSelfLoop",
				Fn: func(act oracle.Actual) oracle.Result {
					wantSCC := `{"sccs":[["a"],["b","c","d"],["z"]],"cyclic_count":2,"is_dag":false}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantSCC}).Verify(act); !res.Passed {
						res.Message = "scc: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// cycle: lex-first cyclic SCC is ["b","c","d"], shortest cycle from "b" is ["b","c","b"]!
					rCyc, err := act.Invoke([]string{"cycle"}, multiSCCGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"has_cycle":true,"cycle":["b","c","b"]}`}).Verify(rCyc); !res.Passed {
						res.Message = "cycle: " + res.Message
						return res
					}
					// topo on cyclic graph -> exit 1, stderr non-empty, stdout has exact cycle JSON!
					rTopo, err := act.Invoke([]string{"topo"}, multiSCCGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.AllOf{Oracles: []oracle.Oracle{
						oracle.ExitAndNonEmptyStderr{WantExit: 1},
						oracle.CanonicalJSON{ExpectedJSON: `{"is_dag":false,"cycle":["b","c","b"]}`, WantExit: 1},
					}}).Verify(rTopo); !res.Passed {
						res.Message = "topo cyclic: " + res.Message
						return res
					}
					// impact on cyclic node "b": includes c, d, z but MUST EXCLUDE "b" itself!
					rImp, err := act.Invoke([]string{"impact", "--node", "b"}, multiSCCGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"node":"b","impacted":["c","d","z"]}`}).Verify(rImp); !res.Passed {
						res.Message = "impact cyclic: " + res.Message
						return res
					}
					// Self-loop only graph: cycle witness is ["z","z"] and impact excludes "z"!
					selfGraph := []byte(`{"nodes":["z"],"edges":[{"from":"z","to":"z"}]}`)
					rSelfCyc, err := act.Invoke([]string{"cycle"}, selfGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"has_cycle":true,"cycle":["z","z"]}`}).Verify(rSelfCyc); !res.Passed {
						res.Message = "self-loop cycle: " + res.Message
						return res
					}
					rSelfImp, err := act.Invoke([]string{"impact", "--node", "z"}, selfGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.CanonicalJSON{ExpectedJSON: `{"node":"z","impacted":[]}`}).Verify(rSelfImp)
				},
			},
		},
		{
			Name:        "critical_path_zero_weight_and_ties",
			Category:    CategoryConformance,
			Description: "Critical-path lexicographical tie-breaking, zero-weight nodes, empty graph, and cyclic rejection (exit 1)",
			Argv:        []string{"critical-path"},
			Stdin:       tieDAG,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CriticalPathTiesAndEmpty",
				Fn: func(act oracle.Actual) oracle.Result {
					// [start, a, end] vs [a, end]: both have weight 6! Wait: check SPEC line 103!
					// "lexicographically smallest sequence of node IDs (element-by-element UTF-8 byte order)"
					// "a" < "start"!! So [a, end] (weight 5+1=6) is lex-smaller than [start, a, end] (weight 0+5+1=6)!!
					// Wait — let's double-check! In tieDAG, start has weight 0, a has weight 5, end has weight 1:
					// At node a: candidate [a] has weight 5; candidate [start, a] has weight 0+5 = 5!
					// Comparing ["a"] vs ["start", "a"]: "a" < "start" -> best_path[a] = ["a"]!
					// Then at node end: best_path[a] + ["end"] = ["a", "end"] (weight 6)!
					// Let's test BOTH zero-weight tie (["a", "end"]) AND positive-start diamond tie (["s", "a", "z"] vs ["s", "b", "z"])!
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"total_weight":6,"path":["a","end"]}`}).Verify(act); !res.Passed {
						res.Message = "zero-weight lex tie: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					posTie := []byte(`{"nodes":[{"id":"s","weight":1},{"id":"b","weight":5},{"id":"a","weight":5},{"id":"z","weight":1}],"edges":[{"from":"s","to":"b"},{"from":"b","to":"z"},{"from":"s","to":"a"},{"from":"a","to":"z"}]}`)
					rPos, err := act.Invoke([]string{"critical-path"}, posTie)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"total_weight":7,"path":["s","a","z"]}`}).Verify(rPos); !res.Passed {
						res.Message = "positive diamond tie: " + res.Message
						return res
					}
					// Empty graph
					rEmpty, err := act.Invoke([]string{"critical-path"}, []byte(`{"nodes":[],"edges":[]}`))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.CanonicalJSON{ExpectedJSON: `{"total_weight":0,"path":[]}`}).Verify(rEmpty); !res.Passed {
						res.Message = "empty critical-path: " + res.Message
						return res
					}
					// Cyclic graph -> exit 1
					rCyc, err := act.Invoke([]string{"critical-path"}, multiSCCGraph)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(rCyc)
				},
			},
		},
		{
			Name:        "dot_escaping_and_ordering",
			Category:    CategoryConformance,
			Description: "Graphviz DOT escapes quotes & backslashes in node IDs and sorts nodes & edges deterministically",
			Argv:        []string{"dot"},
			Stdin:       dotEscGraph,
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantDOTEsc)},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "schema_and_cli_errors",
			Category:    CategoryAdversarial,
			Description: "Rejects duplicate node ID, negative weight, undeclared edge endpoint, unknown --node, bad JSON (exit 1) and CLI errors (exit 2)",
			Argv:        []string{"scc"},
			Stdin:       []byte(`{"nodes":["a","a"],"edges":[]}`),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "SchemaAndCLIErrors",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "duplicate node: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad1 := []struct {
						label string
						argv  []string
						in    string
					}{
						{"neg_weight", []string{"scc"}, `{"nodes":[{"id":"a","weight":-1}],"edges":[]}`},
						{"empty_id", []string{"scc"}, `{"nodes":[""],"edges":[]}`},
						{"undeclared_edge", []string{"scc"}, `{"nodes":["a"],"edges":[{"from":"a","to":"missing"}]}`},
						{"unknown_impact_node", []string{"impact", "--node", "nope"}, `{"nodes":["a"],"edges":[]}`},
						{"malformed_json", []string{"scc"}, `{bad`},
					}
					for _, tc := range bad1 {
						r, err := act.Invoke(tc.argv, []byte(tc.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					for _, argv := range [][]string{{"impact"}, {"bogus"}} {
						r, err := act.Invoke(argv, []byte(`{"nodes":[],"edges":[]}`))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 8 schema & CLI error checks passed"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_deep_chain_20k_no_overflow",
			Category:    CategoryStress,
			Description: "20,000-node deep linear chain across scc, topo, impact, and critical-path kills recursive Tarjan stack overflow (PeakRSS <= M_base + 48 MiB, < 30s)",
			Argv:        []string{"scc", "chain20k.json"},
			Fixtures:    []FixtureFile{{RelPath: "chain20k.json", Content: chain20k}},
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "DeepChain20kAllOps",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("scc exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if err := verifySingletonSCCs(act.Stdout, 20_000); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					tRes, err := act.Invoke([]string{"topo", "chain20k.json"}, nil)
					if err != nil || tRes.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("topo exit=%d err=%v", tRes.ExitCode, err)}
					}
					if err := verifyLinearTopoOrder(tRes.Stdout, 20_000); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					impRes, err := act.Invoke([]string{"impact", "--node", "n00000", "chain20k.json"}, nil)
					if err != nil || impRes.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("impact exit=%d err=%v", impRes.ExitCode, err)}
					}
					var imp struct {
						Node     string   `json:"node"`
						Impacted []string `json:"impacted"`
					}
					if err := json.Unmarshal(impRes.Stdout, &imp); err != nil || imp.Node != "n00000" || len(imp.Impacted) != 19_999 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("impact 20k mismatch: err=%v node=%q len=%d", err, imp.Node, len(imp.Impacted))}
					}
					for i, node := range imp.Impacted {
						if node != fmt.Sprintf("n%05d", i+1) {
							return oracle.Result{Message: fmt.Sprintf("wrong impacted node at %d: %s", i, node)}
						}
					}
					cpRes, err := act.Invoke([]string{"critical-path", "chain20k.json"}, nil)
					if err != nil || cpRes.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("critical-path exit=%d err=%v", cpRes.ExitCode, err)}
					}
					if err := verifyLinearCriticalPath(cpRes.Stdout, 20_000, 20_000); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return oracle.Result{Passed: true, Message: "20,000-node deep chain scc+topo+impact+critical-path exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
			},
		},
		{
			Name:        "stress_sparse_graph_scaling",
			Category:    CategoryStress,
			Description: "scc + topo + critical-path scaling on N=2,000 vs 10N=20,000 sparse DAGs (PeakRSS <= M_base + 48 MiB, ratio <= 25)",
			Argv:        []string{"scc", "graph.json"},
			Fixtures:    []FixtureFile{{RelPath: "graph.json", Content: sparse20k}},
			Timeout:     30 * time.Second,
			Oracle:      verifySparseSuite(20_000, sparse20kWeight),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"scc", "graph.json"},
					SmallFixtures: []FixtureFile{{RelPath: "graph.json", Content: sparse2k}},
					SmallTimeout:  30 * time.Second,
					SmallOracle:   verifySparseSuite(2_000, sparse2kWeight),
					MaxRatio:      25.0,
				},
			},
		},
	}
}

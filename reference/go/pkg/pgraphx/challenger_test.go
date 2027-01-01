package pgraphx

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// Probe 1: Variable-length pattern '*' on cyclic paths and 1<<20 depth boundary.
func TestChallengerVarLenStarCyclicAnd1MDepthBoundary(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 4-node directed cycle + target node: n0 -> n1 -> n2 -> n0, n2 -> target
	for i := 0; i < 4; i++ {
		lbl := []string{"Node"}
		if i == 0 {
			lbl = append(lbl, "Start")
		}
		if i == 3 {
			lbl = append(lbl, "End")
		}
		if _, err := db.AddNode(fmt.Sprintf("n%d", i), lbl, jsonx.ObjectVal()); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.AddEdge("n0", "n1", "LINK", nil)
	_ = db.AddEdge("n1", "n2", "LINK", nil)
	_ = db.AddEdge("n2", "n0", "LINK", nil)
	_ = db.AddEdge("n2", "n3", "LINK", nil)

	// Unbounded '*' on cyclic graph MUST terminate quickly and not do 1<<20 depth iterations!
	type qRes struct {
		pairs []MatchPair
		err   error
	}
	ch := make(chan qRes, 1)
	go func() {
		pairs, qerr := db.Query(`MATCH (a:Start)-[:LINK*]->(b:End) RETURN a.id, b.id`)
		ch <- qRes{pairs: pairs, err: qerr}
	}()

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Query('*') failed: %v", r.err)
		}
		if len(r.pairs) != 1 || r.pairs[0].A != "n0" || r.pairs[0].B != "n3" {
			t.Fatalf("Query('*') got %+v, want [(n0, n3)]", r.pairs)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CYCLE BLOWUP / HANG: unbounded '*' query on 4-node cycle exceeded 3s timeout (maxHop=1<<20 depth-state explosion!)")
	}

	// Also verify the 20-bit depth packing boundary: (peerNID << 20) | nd collides when nd == 1<<20!
	// Probe *1..1048580 on n0->n1->n2->n0 and dense 12-node cycle with '*'.
	ch2 := make(chan qRes, 1)
	go func() {
		pairs, qerr := db.Query(`MATCH (a:Start)-[:LINK*1..1048576]->(b:End) RETURN a.id, b.id`)
		ch2 <- qRes{pairs: pairs, err: qerr}
	}()
	select {
	case r := <-ch2:
		if r.err != nil {
			t.Fatalf("Query('*1..1048576') failed: %v", r.err)
		}
		if len(r.pairs) != 1 || r.pairs[0].A != "n0" || r.pairs[0].B != "n3" {
			t.Fatalf("Query('*1..1048576') got %+v, want [(n0, n3)]", r.pairs)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("DEPTH BOUNDARY BLOWUP: '*1..1048576' on 4-node cycle exceeded 3s timeout")
	}

	// Dense 12-node complete digraph with unbounded '*'
	dbDense, err := Open(filepath.Join(dir, "db_dense_star"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbDense.Close()
	for i := 0; i < 12; i++ {
		lbl := []string{"V"}
		if i == 0 {
			lbl = append(lbl, "Start")
		}
		if i == 11 {
			lbl = append(lbl, "End")
		}
		_, _ = dbDense.AddNode(fmt.Sprintf("d%02d", i), lbl, jsonx.ObjectVal())
	}
	for i := 0; i < 12; i++ {
		for j := 0; j < 12; j++ {
			if i != j {
				_ = dbDense.AddEdge(fmt.Sprintf("d%02d", i), fmt.Sprintf("d%02d", j), "LINK", nil)
			}
		}
	}
	ch3 := make(chan qRes, 1)
	go func() {
		pairs, qerr := dbDense.Query(`MATCH (a:Start)-[:LINK*]->(b:End) RETURN a.id, b.id`)
		ch3 <- qRes{pairs: pairs, err: qerr}
	}()
	select {
	case r := <-ch3:
		if r.err != nil {
			t.Fatalf("Dense Query('*') failed: %v", r.err)
		}
		if len(r.pairs) != 1 || r.pairs[0].A != "d00" || r.pairs[0].B != "d11" {
			t.Fatalf("Dense Query('*') got %+v", r.pairs)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("DENSE CYCLE BLOWUP: unbounded '*' on 12-node complete digraph exceeded 3s timeout (O(V * 2^20) depth-state explosion!)")
	}
}

// Probe 2: Dijkstra tie-breaking, unreachable, zero-weight, and multi-hop vs direct.
func TestChallengerDijkstraEdgeCases(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, id := range []string{"s", "a", "b", "t", "iso"} {
		if _, err := db.AddNode(id, []string{"V"}, jsonx.ObjectVal()); err != nil {
			t.Fatal(err)
		}
	}
	w := func(val float64) *jsonx.Value {
		o := jsonx.ObjectVal()
		o.ObjSet("weight", jsonx.FloatVal(val))
		return o
	}
	// Two equal-weight paths s -> a -> t (cost 2) and s -> b -> t (cost 2); lexicographical tie-break prefers "a"
	_ = db.AddEdge("s", "b", "E", w(1.0))
	_ = db.AddEdge("b", "t", "E", w(1.0))
	_ = db.AddEdge("s", "a", "E", w(1.0))
	_ = db.AddEdge("a", "t", "E", w(1.0))
	// Direct heavy edge s -> t (cost 5.0)
	_ = db.AddEdge("s", "t", "E", w(5.0))

	sp, err := db.ShortestPath("s", "t", "weight", "E")
	if err != nil || !sp.Found || math.Abs(sp.Distance-2.0) > 1e-9 {
		t.Fatalf("ShortestPath got %+v err=%v", sp, err)
	}
	if len(sp.Path) != 3 || sp.Path[0] != "s" || sp.Path[1] != "a" || sp.Path[2] != "t" {
		t.Fatalf("expected lexicographical tie-break [s a t], got %v", sp.Path)
	}

	unreach, err := db.ShortestPath("s", "iso", "weight", "E")
	if err != nil || unreach.Found || len(unreach.Path) != 0 {
		t.Fatalf("expected unreachable Found=false, got %+v err=%v", unreach, err)
	}
}

// Probe 3: 50,000-node single giant cyclic SCC (not just 50k trivial singletons!) without stack overflow.
func TestChallenger50kCycleSingleGiantSCCNoStackOverflow(t *testing.T) {
	dir := t.TempDir()
	nodesFile := filepath.Join(dir, "nodes.json")
	edgesFile := filepath.Join(dir, "edges.json")

	nf, err := os.Create(nodesFile)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = nf.WriteString("[")
	for i := 0; i < 50000; i++ {
		if i > 0 {
			_, _ = nf.WriteString(",")
		}
		fmt.Fprintf(nf, `{"id":"v%05d","labels":["C"],"props":{}}`, i)
	}
	_, _ = nf.WriteString("]")
	_ = nf.Close()

	ef, err := os.Create(edgesFile)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ef.WriteString("[")
	for i := 0; i < 50000; i++ {
		if i > 0 {
			_, _ = ef.WriteString(",")
		}
		nxt := (i + 1) % 50000
		fmt.Fprintf(ef, `{"from":"v%05d","to":"v%05d","type":"NEXT","props":{}}`, i, nxt)
	}
	_, _ = ef.WriteString("]")
	_ = ef.Close()

	db, err := Open(filepath.Join(dir, "db_scc50k"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	nc, ec, err := db.Import(nodesFile, edgesFile, "json")
	if err != nil || nc != 50000 || ec != 50000 {
		t.Fatalf("Import got (%d,%d,%v)", nc, ec, err)
	}

	rep, err := db.SCC("NEXT", false)
	if err != nil {
		t.Fatalf("50k cycle SCC failed: %v", err)
	}
	if rep.SCCCount != 1 || rep.LargestSCC != 50000 || rep.CyclicCount != 1 {
		t.Fatalf("50k cycle SCC mismatch: %+v, want SCCCount=1 LargestSCC=50000 CyclicCount=1", rep)
	}
}

func TestPgraphxSCCFastMatchesGraphxWithSelfLoopsAndDeletions(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db_scc_cmp"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ids := []string{"a", "b", "c", "d", "e", "f", "g"}
	for _, id := range ids {
		if _, err := db.AddNode(id, []string{"N"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Cycle a<->b, self-loop on c, deleted node d, isolated e, chain f->g
	edges := [][3]string{
		{"a", "b", "E"},
		{"b", "a", "E"},
		{"c", "c", "E"},
		{"c", "f", "E"},
		{"f", "g", "E"},
		{"a", "d", "E"},
		{"d", "e", "E"},
		{"f", "e", "OTHER"},
	}
	for _, e := range edges {
		if err := db.AddEdge(e[0], e[1], e[2], nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteNode("d"); err != nil {
		t.Fatal(err)
	}

	for _, et := range []string{"E", ""} {
		fast, err := db.SCC(et, false)
		if err != nil {
			t.Fatalf("SCC(%q, false): %v", et, err)
		}
		full, err := db.SCC(et, true)
		if err != nil {
			t.Fatalf("SCC(%q, true): %v", et, err)
		}
		if fast.SCCCount != full.SCCCount || fast.LargestSCC != full.LargestSCC || fast.CyclicCount != full.CyclicCount {
			t.Fatalf("SCC(%q) mismatch: fast=%+v full=%+v", et, fast, full)
		}
	}
}

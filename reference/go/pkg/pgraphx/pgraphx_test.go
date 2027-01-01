package pgraphx

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestPgraphxImportCRUDCypherAndPersist(t *testing.T) {
	dir := t.TempDir()
	nodesFile := filepath.Join(dir, "nodes.json")
	edgesFile := filepath.Join(dir, "edges.json")
	_ = os.WriteFile(nodesFile, []byte(`[
		{"id":"u1","labels":["User","Hub"],"props":{"role":"eng","age":30,"active":true}},
		{"id":"u2","labels":["User"],"props":{"role":"pm","age":28,"active":true}},
		{"id":"u3","labels":["User","Target"],"props":{"role":"eng","age":22,"active":true}},
		{"id":"u4","labels":["User","Target"],"props":{"role":"eng","age":35,"active":false}}
	]`), 0o644)
	_ = os.WriteFile(edgesFile, []byte(`[
		{"from":"u1","to":"u2","type":"FOLLOWS","props":{"weight":2.0}},
		{"from":"u2","to":"u3","type":"FOLLOWS","props":{"weight":1.5}},
		{"from":"u3","to":"u4","type":"FOLLOWS","props":{"weight":1.0}},
		{"from":"u1","to":"u4","type":"FOLLOWS","props":{"weight":10.0}}
	]`), 0o644)

	dbDir := filepath.Join(dir, "db")
	db, err := Open(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	nc, ec, err := db.Import(nodesFile, edgesFile, "json")
	if err != nil || nc != 4 || ec != 4 {
		db.Close()
		t.Fatalf("Import got (%d,%d,%v)", nc, ec, err)
	}

	res, err := db.Query(`MATCH (a:User {role: "eng"})-[:FOLLOWS*1..3]->(b:Target) WHERE a.age >= 25 AND b.active == true RETURN a.id, b.id ORDER BY a.id, b.id`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].A != "u1" || res[0].B != "u3" {
		db.Close()
		t.Fatalf("unexpected Cypher result: %+v", res)
	}

	sp, err := db.ShortestPath("u1", "u4", "weight", "FOLLOWS")
	if err != nil || !sp.Found || math.Abs(sp.Distance-4.5) > 1e-6 || len(sp.Path) != 4 {
		db.Close()
		t.Fatalf("ShortestPath unexpected: %+v err=%v", sp, err)
	}

	// Mutate via CRUD and verify incident edge cleanup + persistence across reopen
	if err := db.DeleteNode("u2"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	sp2, err := db2.ShortestPath("u1", "u4", "weight", "FOLLOWS")
	if err != nil || !sp2.Found || math.Abs(sp2.Distance-10.0) > 1e-6 {
		t.Fatalf("after DeleteNode(u2), expected direct 10.0 edge, got %+v err=%v", sp2, err)
	}
}

func TestPgraphxDenseCyclePruningAnd50kChainSCC(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Dense 20-node complete cyclic digraph (would blow up O(20^8) without (nid, depth) pruning!)
	for i := 0; i < 20; i++ {
		lbls := []string{"Node"}
		if i == 0 {
			lbls = append(lbls, "Hub")
		}
		if i >= 15 {
			lbls = append(lbls, "Target")
		}
		if _, err := db.AddNode(fmt.Sprintf("c%02d", i), lbls, jsonx.ObjectVal()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		for j := 0; j < 20; j++ {
			if i != j {
				if err := db.AddEdge(fmt.Sprintf("c%02d", i), fmt.Sprintf("c%02d", j), "LINK", nil); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	res, err := db.Query(`MATCH (a:Hub)-[:LINK*1..8]->(b:Target) RETURN a.id, b.id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 5 {
		t.Fatalf("expected 5 matches in dense cycle *1..8, got %d: %+v", len(res), res)
	}

	sccRep, err := db.SCC("LINK", false)
	if err != nil {
		t.Fatal(err)
	}
	if sccRep.SCCCount != 1 || sccRep.LargestSCC != 20 || sccRep.CyclicCount != 1 {
		t.Fatalf("unexpected dense SCC: %+v", sccRep)
	}
}

func TestPgraphx50kChainIterativeAndNegativeWeight(t *testing.T) {
	dir := t.TempDir()
	nodesFile := filepath.Join(dir, "nodes.json")
	edgesFile := filepath.Join(dir, "edges.json")

	nf, _ := os.Create(nodesFile)
	nf.WriteString("[")
	for i := 0; i < 50000; i++ {
		if i > 0 {
			nf.WriteString(",")
		}
		fmt.Fprintf(nf, `{"id":"n%05d","labels":["Chain"],"props":{"i":%d}}`, i, i)
	}
	nf.WriteString("]")
	nf.Close()

	ef, _ := os.Create(edgesFile)
	ef.WriteString("[")
	for i := 0; i < 49999; i++ {
		if i > 0 {
			ef.WriteString(",")
		}
		fmt.Fprintf(ef, `{"from":"n%05d","to":"n%05d","type":"NEXT","props":{"weight":1}}`, i, i+1)
	}
	// Add one negative edge from n00000 -> n00002 to test negative weight rejection
	fmt.Fprintf(ef, `,{"from":"n00000","to":"n00002","type":"NEG","props":{"weight":-3.5}}`)
	ef.WriteString("]")
	ef.Close()

	db, err := Open(filepath.Join(dir, "db50k"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	nc, ec, err := db.Import(nodesFile, edgesFile, "json")
	if err != nil || nc != 50000 || ec != 50000 {
		t.Fatalf("50k import got (%d,%d,%v)", nc, ec, err)
	}

	scc, err := db.SCC("NEXT", false)
	if err != nil {
		t.Fatal(err)
	}
	if scc.SCCCount != 50000 || scc.LargestSCC != 1 {
		t.Fatalf("50k chain SCC unexpected: %+v", scc)
	}

	if _, err := db.ShortestPath("n00000", "n00002", "weight", "NEG"); err == nil {
		t.Fatalf("expected error on negative edge weight")
	}
}

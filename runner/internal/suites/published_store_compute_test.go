package suites

import (
	"fmt"
	"math"
	"testing"
)

func TestPublishedBM25RankAndScores(t *testing.T) {
	docs := []byte("{\"id\":1,\"text\":\"storage engine\"}\n")
	q := []s73Query{s73QueryAt(0)}
	gold := fmt.Sprintf("{\"total_hits\":1,\"hits\":[{\"doc_id\":1,\"score\":%.9f}]}\n", 2*math.Log(4./3))
	if e := s73CheckBatch(docs, q, []byte(gold)); e != nil {
		t.Fatal(e)
	}
	if s73CheckBatch(docs, q, []byte("{\"total_hits\":1,\"hits\":[{\"doc_id\":1,\"score\":0}]}\n")) == nil {
		t.Fatal("wrong ranking score accepted")
	}
	if s73CheckBatch(docs, q, nil) == nil {
		t.Fatal("missing result accepted")
	}
}
func TestPublishedJoinPlansAndRows(t *testing.T) {
	for _, p := range []string{"HashJoin", "IndexJoin", "NestedLoop(Scan A, IndexScan B)"} {
		if !s75EfficientPlan(p) {
			t.Fatal(p)
		}
	}
	if s75EfficientPlan("NestedLoop(Scan A, Scan B)") {
		t.Fatal("plain nested loop accepted")
	}
	// 4 rows: groups k0=0+2 and k1=1+3.
	if e := s75CheckGroups([]byte("1\t4\n0\t2\n"), 4); e != nil {
		t.Fatal(e)
	}
	if s75CheckGroups([]byte("1\t4\n1\t4\n"), 4) == nil {
		t.Fatal("duplicate aggregate accepted")
	}
}
func TestPublishedSpectrumRequiresMeasuredValues(t *testing.T) {
	if s84CheckSpectrum(map[string]any{"parseval_rel_err": 0}, s84MakePureSineWAV(44100, 4096, 1000), 4096) == nil {
		t.Fatal("missing energies and peaks accepted")
	}
}
func TestPublishedFFIRequiresActualResults(t *testing.T) {
	if s90StressResults(map[string]any{"active_allocs": 0}, 100) == nil {
		t.Fatal("missing sorted records accepted")
	}
}

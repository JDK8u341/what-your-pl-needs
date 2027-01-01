package colx

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Probe 1: Bit-exact -0.0 (math.Signbit) and subnormal math.SmallestNonzeroFloat64 Gorilla XOR roundtrip
// both in-memory AND through on-disk RowGroup Writer/Reader + NULL bitmap + CSV ingest.
func TestChallengerGorillaNegZeroSubnormalBitExactFileRoundtrip(t *testing.T) {
	negZero := math.Copysign(0.0, -1.0)
	posZero := 0.0
	if !math.Signbit(negZero) || math.Signbit(posZero) {
		t.Fatal("test setup sanity check failed")
	}

	vals := []float64{
		negZero,
		negZero, // xor == 0 after -0.0
		posZero, // xor == 0x8000000000000000 (only sign bit flips!)
		negZero, // flips back to -0.0
		math.SmallestNonzeroFloat64,
		math.SmallestNonzeroFloat64 * 3,
		-math.SmallestNonzeroFloat64,
		math.Float64frombits(0x0008000000000001), // subnormal
		math.Inf(1),
		math.Inf(-1),
		math.Float64frombits(0x7ff8000000001234), // custom quiet NaN payload
		math.MaxFloat64,
		-math.MaxFloat64,
	}

	// Direct codec check
	enc := GorillaEncode(vals)
	dec, err := GorillaDecode(enc, len(vals))
	if err != nil {
		t.Fatalf("GorillaDecode: %v", err)
	}
	for i, want := range vals {
		if math.Float64bits(dec[i]) != math.Float64bits(want) {
			t.Fatalf("direct idx %d bit mismatch: got=%016x want=%016x", i, math.Float64bits(dec[i]), math.Float64bits(want))
		}
		if math.Signbit(dec[i]) != math.Signbit(want) {
			t.Fatalf("direct idx %d signbit mismatch: got=%v want=%v", i, math.Signbit(dec[i]), math.Signbit(want))
		}
	}

	// Full on-disk Writer -> Reader roundtrip with interleaved NULLs
	path := filepath.Join(t.TempDir(), "edge_floats.col")
	schema := Schema{
		{Name: "ts", Type: TypeTimestamp},
		{Name: "val", Type: TypeFloat64},
	}
	w, err := NewWriter(path, schema, 4)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range vals {
		if err := w.AddRow([]Cell{{I64: int64(i * 100)}, {F64: v}}); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			if err := w.AddRow([]Cell{{I64: int64(i*100 + 50)}, {IsNull: true}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	rd, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()

	var got []float64
	for rgIdx := range rd.RowGroups {
		cv, err := rd.ReadColumnChunk(rgIdx, 1)
		if err != nil {
			t.Fatalf("ReadColumnChunk(%d): %v", rgIdx, err)
		}
		got = append(got, cv.F64Vals...)
	}
	if len(got) != len(vals) {
		t.Fatalf("decoded count=%d want=%d", len(got), len(vals))
	}
	for i, want := range vals {
		if math.Float64bits(got[i]) != math.Float64bits(want) {
			t.Fatalf("file idx %d bit mismatch: got=%016x want=%016x", i, math.Float64bits(got[i]), math.Float64bits(want))
		}
	}
}

// Probe 2: True Zone-Map block skipping (proving pruned RowGroups are NOT even read/CRC-checked!).
func TestChallengerZoneMapTrueBlockSkipping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zonemap.col")
	schema := Schema{
		{Name: "ts", Type: TypeTimestamp},
		{Name: "host", Type: TypeString},
		{Name: "cpu", Type: TypeFloat64},
	}

	var csv strings.Builder
	csv.WriteString("ts,host,cpu\n")
	// 10 row groups of 100 rows each
	for rg := 0; rg < 10; rg++ {
		for i := 0; i < 100; i++ {
			ts := int64(1000000 + rg*10000 + i*10)
			host := fmt.Sprintf("node-%02d", rg)
			cpu := float64(rg*10) + float64(i%5)
			csv.WriteString(fmt.Sprintf("%d,%s,%.1f\n", ts, host, cpu))
		}
	}
	if err := IngestCSV(strings.NewReader(csv.String()), schema, path, 100); err != nil {
		t.Fatal(err)
	}

	// Corrupt chunk 0 of RowGroup 0..4 and 6..9 on disk! Only RowGroup 5 remains uncorrupted!
	rd0, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	rgMeta := append([]RowGroup(nil), rd0.RowGroups...)
	_ = rd0.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for rgIdx, rg := range rgMeta {
		if rgIdx == 5 {
			continue
		}
		// Flip a byte inside chunk 0 (ts) of pruned row groups!
		off := rg.Chunks[0].Offset + uint64(rg.Chunks[0].Length)/2
		raw[off] ^= 0xFF
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	rd, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()

	// Query targeting strictly RG #5: [1050000, 1051000) -> MUST skip RGs 0..4 and 6..9 completely without touching their corrupted bytes!
	qs, err := ParseQuerySpec([]byte(`{
		"where": [{"col":"ts","op":">=","val":1050000},{"col":"ts","op":"<","val":1051000}],
		"group_by": ["host"],
		"aggs": [{"fn":"count","col":"*","alias":"cnt"},{"fn":"min","col":"cpu","alias":"mn"},{"fn":"max","col":"cpu","alias":"mx"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := rd.ExecuteQuery(qs)
	if err != nil {
		t.Fatalf("ExecuteQuery touched pruned corrupted row groups! err=%v", err)
	}
	if res.RowGroupsTotal != 10 || res.RowGroupsScanned != 1 {
		t.Fatalf("expected 1/10 row groups scanned, got %d/%d", res.RowGroupsScanned, res.RowGroupsTotal)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(res.Rows))
	}
}

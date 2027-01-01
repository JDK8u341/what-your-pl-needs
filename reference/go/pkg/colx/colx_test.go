package colx

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGorillaEdgeFloatsBitExact(t *testing.T) {
	vals := []float64{
		0.0,
		math.Copysign(0.0, -1), // -0.0!
		math.SmallestNonzeroFloat64,
		-math.SmallestNonzeroFloat64,
		1.0,
		1.0,
		1.0,
		1e308,
		-1e308,
		math.Inf(1),
		math.Inf(-1),
		math.NaN(),
		3.141592653589793,
	}
	enc := GorillaEncode(vals)
	dec, err := GorillaDecode(enc, len(vals))
	if err != nil {
		t.Fatalf("GorillaDecode: %v", err)
	}
	if len(dec) != len(vals) {
		t.Fatalf("len=%d want=%d", len(dec), len(vals))
	}
	for i := range vals {
		b1 := math.Float64bits(vals[i])
		b2 := math.Float64bits(dec[i])
		if b1 != b2 {
			t.Fatalf("idx %d bit mismatch: got=%016x want=%016x", i, b2, b1)
		}
	}
}

func TestDeltaOfDeltaAndZoneMapPruning(t *testing.T) {
	dir := t.TempDir()
	colPath := filepath.Join(dir, "metrics.col")
	schema := Schema{
		{Name: "ts", Type: TypeTimestamp},
		{Name: "host", Type: TypeString},
		{Name: "cpu", Type: TypeFloat64},
		{Name: "code", Type: TypeInt64},
	}

	var csv strings.Builder
	csv.WriteString("ts,host,cpu,code\n")
	for rg := 0; rg < 20; rg++ {
		for i := 0; i < 200; i++ {
			ts := 1700000000 + int64(rg*1000+i*5)
			host := fmt.Sprintf("h%d", i%3)
			cpu := 10.0 + float64(rg) + float64(i%5)*0.5
			if i%10 == 0 {
				csv.WriteString(fmt.Sprintf("%d,%s,null,%d\n", ts, host, 200))
			} else {
				csv.WriteString(fmt.Sprintf("%d,%s,%.2f,%d\n", ts, host, cpu, 200))
			}
		}
	}

	if err := IngestCSV(strings.NewReader(csv.String()), schema, colPath, 200); err != nil {
		t.Fatalf("IngestCSV: %v", err)
	}
	rd, err := OpenReader(colPath)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer rd.Close()

	qs, err := ParseQuerySpec([]byte(`{
		"where": [{"col":"ts","op":">=","val":1700012000},{"col":"ts","op":"<","val":1700012500}],
		"time_bucket": {"col":"ts","interval":1000,"alias":"bucket"},
		"group_by": ["host"],
		"aggs": [{"fn":"count","col":"*","alias":"cnt"},{"fn":"avg","col":"cpu","alias":"a"}]
	}`))
	if err != nil {
		t.Fatalf("ParseQuerySpec: %v", err)
	}
	res, err := rd.ExecuteQuery(qs)
	if err != nil {
		t.Fatalf("ExecuteQuery: %v", err)
	}
	if res.RowGroupsTotal != 20 || res.RowGroupsScanned != 1 {
		t.Fatalf("expected 1/20 row groups scanned, got %d/%d", res.RowGroupsScanned, res.RowGroupsTotal)
	}
	if len(res.Rows) != 3 {
		t.Fatalf("expected 3 host groups, got %d", len(res.Rows))
	}

	// Verify CRC corruption detection
	_ = rd.Close()
	raw, _ := os.ReadFile(colPath)
	raw[24] ^= 0xFF
	_ = os.WriteFile(colPath, raw, 0o644)
	rd2, err := OpenReader(colPath)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer rd2.Close()
	if _, err := rd2.ReadColumnChunk(0, 0); err == nil {
		t.Fatal("expected CRC mismatch error")
	}
}

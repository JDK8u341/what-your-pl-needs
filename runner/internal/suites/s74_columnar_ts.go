package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s74ColumnarTS() ChallengeSuite {
	return ChallengeSuite{
		ID:              74,
		Slug:            "columnar-ts",
		Title:           "Columnar Time-Series Engine with Gorilla XOR & Zone-Map Pruning",
		Stage:           8,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-06", "DP-12", "DP-14"},
		Reuses:          []int{8, 9, 11, 22, 24, 26},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_ingest_export_and_stats",
					Category:    "smoke",
					Description: "Ingest CSV into .col container, export back, and inspect stats",
					Timeout:     15 * time.Second,
					CustomRun:   s74RunSmoke,
				},
				{
					Name:        "gorilla_bit_exact_and_zone_map_pruning",
					Category:    "conformance",
					Description: "Bit-exact -0.0 & subnormal float64 roundtrip + Zone-Map row-group pruning across 20 row groups",
					Timeout:     25 * time.Second,
					CustomRun:   s74RunConformance,
				},
				{
					Name:        "corrupt_col_crc_and_bad_flags",
					Category:    "adversarial",
					Description: "Corrupted .col data triggers CRC failure; invalid subcommand returns exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s74RunAdversarial,
				},
				{
					Name:               "stress_500k_telemetry_compression_and_olap",
					Category:           "stress",
					Description:        "50,000 vs 500,000 time-series rows verifying <=25% CSV size and bounded RSS",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 64 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 64 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s74MakeStress(50000),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s74MakeStress(500000),
				},
			}
		},
	}
}

func s74SchemaJSON() []byte {
	return []byte(`[
		{"name":"ts","type":"timestamp_ns"},
		{"name":"host","type":"string"},
		{"name":"cpu","type":"float64"}
	]`)
}

func s74RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s74-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	schemaPath := filepath.Join(dir, "schema.json")
	csvPath := filepath.Join(dir, "in.csv")
	colPath := filepath.Join(dir, "out.col")
	_ = s8WriteFile(schemaPath, s74SchemaJSON())
	_ = s8WriteFile(csvPath, []byte("ts,host,cpu\n1000,h1,0.5\n2000,h2,0.75\n3000,h1,0.25\n"))

	oi := s8RunCLI(ctx, dir, nil, 10*time.Second, "ingest", "--input", csvPath, "--format", "csv", "--schema", schemaPath, "--out", colPath, "--row-group-rows", "2")
	if oi.ExitCode != 0 {
		return s8Fail("ingest failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
	}
	oe := s8RunCLI(ctx, dir, nil, 10*time.Second, "export", "--file", colPath, "--format", "csv")
	peak := s7MaxU64(oi.PeakRSSBytes, oe.PeakRSSBytes)
	if oe.ExitCode != 0 || !strings.Contains(string(oe.Stdout), "1000,h1,0.5") {
		return s8Fail("export mismatch: "+string(oe.Stdout), 2, peak, time.Since(start), oe)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s74RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s74-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	schemaPath := filepath.Join(dir, "schema.json")
	csvPath := filepath.Join(dir, "special.csv")
	colPath := filepath.Join(dir, "special.col")
	_ = s8WriteFile(schemaPath, []byte(`[{"name":"ts","type":"timestamp_ns"},{"name":"val","type":"float64"}]`))
	subnormal := fmt.Sprintf("%.17e", math.SmallestNonzeroFloat64)
	_ = s8WriteFile(csvPath, []byte(fmt.Sprintf("ts,val\n100,-0.0\n200,%s\n300,0.0\n400,3.141592653589793\n", subnormal)))

	oi := s8RunCLI(ctx, dir, nil, 10*time.Second, "ingest", "--input", csvPath, "--format", "csv", "--schema", schemaPath, "--out", colPath, "--row-group-rows", "100")
	if oi.ExitCode != 0 {
		return s8Fail("special float ingest failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
	}
	oe := s8RunCLI(ctx, dir, nil, 10*time.Second, "export", "--file", colPath, "--format", "jsonl")
	peak := s7MaxU64(oi.PeakRSSBytes, oe.PeakRSSBytes)
	if oe.ExitCode != 0 {
		return s8Fail("export jsonl failed", 2, peak, time.Since(start), oe)
	}
	if !strings.Contains(string(oe.Stdout), `"val":-0.0`) {
		return s8Fail("-0.0 sign bit lost in Gorilla XOR roundtrip: "+string(oe.Stdout), 2, peak, time.Since(start), oe)
	}
	wantRows := []struct {
		ts   int64
		bits uint64
	}{
		{100, math.Float64bits(math.Copysign(0, -1))},
		{200, math.Float64bits(math.SmallestNonzeroFloat64)},
		{300, math.Float64bits(0.0)},
		{400, math.Float64bits(3.141592653589793)},
	}
	outLines := strings.Split(strings.TrimSpace(string(oe.Stdout)), "\n")
	if len(outLines) != len(wantRows) {
		return s8Fail(fmt.Sprintf("special float line count=%d want=%d: %s", len(outLines), len(wantRows), string(oe.Stdout)), 2, peak, time.Since(start), oe)
	}
	for i, ln := range outLines {
		var rec struct {
			TS  int64   `json:"ts"`
			Val float64 `json:"val"`
		}
		if uerr := json.Unmarshal([]byte(ln), &rec); uerr != nil {
			return s8Fail(fmt.Sprintf("parse line %d (%q): %v", i, ln, uerr), 2, peak, time.Since(start), oe)
		}
		if rec.TS != wantRows[i].ts || math.Float64bits(rec.Val) != wantRows[i].bits {
			return s8Fail(fmt.Sprintf("row %d float64 bits mismatch: ts=%d gotBits=0x%016x wantBits=0x%016x line=%q",
				i, rec.TS, math.Float64bits(rec.Val), wantRows[i].bits, ln), 2, peak, time.Since(start), oe)
		}
	}

	// Zone-Map Pruning test across 20 row groups (200 rows * 20 = 4000 rows, ts monotonically increasing)
	s2 := filepath.Join(dir, "s2.json")
	c2 := filepath.Join(dir, "zm.csv")
	col2 := filepath.Join(dir, "zm.col")
	specPath := filepath.Join(dir, "q.json")
	_ = s8WriteFile(s2, s74SchemaJSON())
	var cb bytes.Buffer
	cb.WriteString("ts,host,cpu\n")
	for i := 0; i < 4000; i++ {
		cb.WriteString(fmt.Sprintf("%d,host_%d,%.2f\n", int64(i)*1000, i%5, float64(i%100)*0.5))
	}
	_ = s8WriteFile(c2, cb.Bytes())
	_ = s8WriteFile(specPath, []byte(`{"where":[{"col":"ts","op":">=","val":3850000}],"aggs":[{"fn":"count","col":"*","alias":"cnt"}]}`))

	o2 := s8RunCLI(ctx, dir, nil, 15*time.Second, "ingest", "--input", c2, "--format", "csv", "--schema", s2, "--out", col2, "--row-group-rows", "200")
	peak = s7MaxU64(peak, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s8Fail("zm ingest failed", 3, peak, time.Since(start), o2)
	}
	oq := s8RunCLI(ctx, dir, nil, 10*time.Second, "query", "--file", col2, "--spec", specPath)
	peak = s7MaxU64(peak, oq.PeakRSSBytes)
	if oq.ExitCode != 0 {
		return s8Fail("zm query failed", 4, peak, time.Since(start), oq)
	}
	qm, err := s8ParseJSONObject(oq.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 4, peak, time.Since(start), oq)
	}
	tot, _ := s7ToInt64(qm["row_groups_total"])
	scanned, _ := s7ToInt64(qm["row_groups_scanned"])
	if tot != 20 || scanned > 2 {
		return s8Fail(fmt.Sprintf("zone-map failed to prune: scanned=%d total=%d", scanned, tot), 4, peak, time.Since(start), oq)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s74RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s74-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	schemaPath := filepath.Join(dir, "schema.json")
	csvPath := filepath.Join(dir, "in.csv")
	colPath := filepath.Join(dir, "out.col")
	_ = s8WriteFile(schemaPath, s74SchemaJSON())
	_ = s8WriteFile(csvPath, []byte("ts,host,cpu\n1000,h1,0.5\n2000,h2,0.75\n"))

	o1 := s8RunCLI(ctx, dir, nil, 10*time.Second, "ingest", "--input", csvPath, "--format", "csv", "--schema", schemaPath, "--out", colPath)
	if o1.ExitCode != 0 {
		return s8Fail("seed ingest failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	raw, _ := os.ReadFile(colPath)
	if len(raw) > 30 {
		raw[len(raw)/2] ^= 0xFF
		_ = os.WriteFile(colPath, raw, 0o644)
	}
	o2 := s8RunCLI(ctx, dir, nil, 10*time.Second, "export", "--file", colPath, "--format", "csv")
	if o2.ExitCode == 0 || len(bytes.TrimSpace(o2.Stderr)) == 0 {
		return s8Fail("expected corrupt .col export to fail", 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), time.Since(start), o2)
	}
	o3 := s8RunCLI(ctx, dir, nil, 5*time.Second, "bogus")
	if o3.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", o3.ExitCode), 3, o2.PeakRSSBytes, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), InvocationCount: 3}
}

func s74MakeStress(nRows int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s74-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		schemaPath := filepath.Join(dir, "schema.json")
		csvPath := filepath.Join(dir, "ts.csv")
		colPath := filepath.Join(dir, "ts.col")
		_ = s8WriteFile(schemaPath, s74SchemaJSON())

		f, err := os.Create(csvPath)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		_, _ = f.WriteString("ts,host,cpu\n")
		hosts := []string{"prod-web-01", "prod-web-02", "prod-db-01", "prod-cache-01"}
		var chunk bytes.Buffer
		for i := 0; i < nRows; i++ {
			cell := ""
			if i%10 != 0 {
				cell = fmt.Sprintf("%.2f", 42.+float64(i%8)*.25)
			}
			chunk.WriteString(fmt.Sprintf("%d,%s,%s\n", int64(1700000000000)+int64(i)*1000000, hosts[i&3], cell))
			if chunk.Len() >= 64*1024 {
				_, _ = f.Write(chunk.Bytes())
				chunk.Reset()
			}
		}
		if chunk.Len() > 0 {
			_, _ = f.Write(chunk.Bytes())
		}
		_ = f.Close()
		csvStat, _ := os.Stat(csvPath)

		oi := s8RunCLI(ctx, dir, nil, 40*time.Second, "ingest", "--input", csvPath, "--format", "csv", "--schema", schemaPath, "--out", colPath, "--row-group-rows", "512")
		if oi.ExitCode != 0 {
			return s8Fail("stress ingest failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		colStat, err := os.Stat(colPath)
		if err != nil {
			return s8Fail("missing output col file", 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		if float64(colStat.Size()) > 0.25*float64(csvStat.Size()) {
			return s8Fail(fmt.Sprintf("compression > 25%% CSV: col=%d csv=%d", colStat.Size(), csvStat.Size()), 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		// Verify zone-map pruned query accuracy on last 1,000 rows
		cutoffTs := int64(1700000000000) + int64(nRows-1000)*1000000
		qSpec := filepath.Join(dir, "stress_q.json")
		_ = s8WriteFile(qSpec, []byte(fmt.Sprintf(`{"where":[{"col":"ts","op":">=","val":%d}],"aggs":[{"fn":"count","col":"*","alias":"cnt"}]}`, cutoffTs)))
		oq := s8RunCLI(ctx, dir, nil, 20*time.Second, "query", "--file", colPath, "--spec", qSpec)
		peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
		if oq.ExitCode != 0 {
			return s8Fail("stress query failed", 2, peak, time.Since(start), oq)
		}
		qm, err := s8ParseJSONObject(oq.Stdout)
		if err != nil {
			return s8Fail(err.Error(), 2, peak, time.Since(start), oq)
		}
		rows, _ := qm["rows"].([]any)
		if len(rows) != 1 {
			return s8Fail("stress query expected 1 agg row: "+string(oq.Stdout), 2, peak, time.Since(start), oq)
		}
		row, _ := rows[0].(map[string]any)
		cnt, _ := s7ToInt64(row["cnt"])
		scanned, sok := s7ToInt64(qm["row_groups_scanned"])
		groups, gok := s7ToInt64(qm["row_groups_total"])
		if !sok || !gok || groups != int64((nRows+511)/512) || scanned <= 0 || 20*scanned >= groups {
			return s8Fail(fmt.Sprintf("zone map scanned %d/%d groups; require < 5%%", scanned, groups), 2, peak, time.Since(start), oq)
		}
		if cnt != 1000 {
			return s8Fail(fmt.Sprintf("stress query count=%d want=1000", cnt), 2, peak, time.Since(start), oq)
		}

		_ = s8WriteFile(qSpec, []byte(`{"time_bucket":{"col":"ts","interval":1000000000,"alias":"bucket"},"group_by":["host"],"aggs":[{"fn":"count","col":"*","alias":"cnt"},{"fn":"sum","col":"cpu","alias":"s"},{"fn":"avg","col":"cpu","alias":"a"}]}`))
		agg := s8RunCLI(ctx, dir, nil, 20*time.Second, "query", "--file", colPath, "--spec", qSpec)
		peak = s7MaxU64(peak, agg.PeakRSSBytes)
		if agg.ExitCode != 0 {
			return s8Fail("full group-by failed", 3, peak, time.Since(start), agg)
		}
		if err := s74Groups(agg.Stdout, nRows, hosts); err != nil {
			return s8Fail(err.Error(), 3, peak, time.Since(start), agg)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
	}
}

func s74Groups(data []byte, n int, hosts []string) error {
	m, err := s8ParseJSONObject(data)
	if err != nil {
		return err
	}
	rows, _ := m["rows"].([]any)
	type key struct {
		ts   int64
		host string
	}
	type tally struct {
		count, n int
		sum      float64
	}
	want := map[key]tally{}
	for i := 0; i < n; i++ {
		k := key{(1700000000000 + int64(i)*1000000) / 1000000000 * 1000000000, hosts[i&3]}
		v := want[k]
		v.count++
		if i%10 != 0 {
			v.n++
			v.sum += 42 + float64(i%8)*.25
		}
		want[k] = v
	}
	if len(want) != len(rows) {
		return fmt.Errorf("group count %d, want %d", len(rows), len(want))
	}
	for _, v := range rows {
		r, _ := v.(map[string]any)
		ts, tok := s7ToInt64(r["bucket"])
		host, hok := r["host"].(string)
		k := key{ts, host}
		t, yes := want[k]
		cnt, co := s7ToInt64(r["cnt"])
		sum, so := s8ToFloat(r["s"])
		avg, ao := s8ToFloat(r["a"])
		if !tok || !hok || !co || !so || !ao || !yes || cnt != int64(t.count) || math.Abs(sum-t.sum) > 1e-6 || math.Abs(avg-t.sum/float64(t.n)) > 1e-6 {
			return fmt.Errorf("wrong/duplicate bucket aggregate %+v (%v)", k, r)
		}
		delete(want, k)
	}
	return nil
}

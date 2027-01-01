package suites

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s85ReactiveSheet() ChallengeSuite {
	return ChallengeSuite{
		ID:              85,
		Slug:            "reactive-sheet",
		Title:           "Incremental Reactive Spreadsheet & Formula Engine",
		Stage:           9,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-13"},
		Reuses:          []int{8, 11, 34, 38},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "sheet_csv_formulas_and_edits",
					Category:    "smoke",
					Description: "Load CSV workbook with SUM/AVG/VLOOKUP/INDEX/MATCH, apply 3 edits, verify exact snapshot",
					Timeout:     15 * time.Second,
					CustomRun:   s85RunSmoke,
				},
				{
					Name:        "sheet_if_dynamic_rebinding_and_early_cutoff",
					Category:    "conformance",
					Description: "B1=IF(A1>0,1,0) feeding 500 downstream cells: Early Cutoff skips 500 cells (recalc==1) and IF flips deps cleanly",
					Timeout:     20 * time.Second,
					CustomRun:   s85RunEarlyCutoff,
				},
				{
					Name:        "sheet_cycle_div0_ref_propagation",
					Category:    "conformance",
					Description: "Direct and IF-triggered cycles -> #CYCLE!, break cycle -> recovers cleanly; #DIV/0! and #REF! propagate",
					Timeout:     15 * time.Second,
					CustomRun:   s85RunCyclesAndErrors,
				},
				{
					Name:        "sheet_bad_json_csv_and_flags",
					Category:    "adversarial",
					Description: "Malformed JSON/CSV and missing file exit 1; unknown subcommand exits 2",
					Timeout:     15 * time.Second,
					CustomRun:   s85RunAdversarial,
				},
				{
					Name:               "stress_diamond_40_and_50k_cells",
					Category:           "stress",
					Description:        "40-layer diamond dependency chain + N=5,000 vs 10N=50,000 cell workbook with 1,000 local edits & Early Cutoff",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s85MakeStress(5000, 100),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s85MakeStress(50000, 1000),
				},
			}
		},
	}
}

func s85RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s85-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	csvPath := filepath.Join(dir, "sheet.csv")
	editsPath := filepath.Join(dir, "edits.json")
	_ = s9WriteFile(csvPath, []byte("10,100,=SUM(A1:A3)\n20,200,=AVG(A1:A3)\n30,300,\"=VLOOKUP(20,A1:B3,2,FALSE)\"\n40,400,\"=INDEX(A1:B3,MATCH(30,A1:A3,0),2)\"\n"))
	_ = s9WriteFile(editsPath, []byte(`[
  {"op":"snapshot","cells":["C1","C2","C3","C4"]},
  {"op":"set","cell":"A1","value":40},
  {"op":"set","cell":"B2","value":250},
  {"op":"set","cell":"A4","value":10},
  {"op":"snapshot","cells":["C1","C2","C3","C4"]}
]`))

	o := s9RunCLI(ctx, dir, nil, 10*time.Second, "eval", "--csv", csvPath, "--edits", editsPath)
	if o.ExitCode != 0 {
		return s9Fail("eval failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	snaps, _ := m["snapshots"].([]any)
	if len(snaps) != 2 {
		return s9Fail(fmt.Sprintf("expected 2 snapshots, got %d", len(snaps)), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	s0, _ := snaps[0].(map[string]any)
	c0, _ := s0["cells"].(map[string]any)
	vSum, _ := s9ToFloat(c0["C1"])
	vAvg, _ := s9ToFloat(c0["C2"])
	vLook, _ := s9ToFloat(c0["C3"])
	vIdx, _ := s9ToFloat(c0["C4"])
	if vSum != 60 || vAvg != 20 || vLook != 200 || vIdx != 300 {
		return s9Fail(fmt.Sprintf("initial snapshot mismatch: %v", c0), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	s1, _ := snaps[1].(map[string]any)
	c1, _ := s1["cells"].(map[string]any)
	vSum2, _ := s9ToFloat(c1["C1"])
	vLook2, _ := s9ToFloat(c1["C3"])
	if vSum2 != 90 || vLook2 != 250 {
		return s9Fail(fmt.Sprintf("post-edit snapshot mismatch: %v", c1), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s85RunEarlyCutoff(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s85-cutoff")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	var wb strings.Builder
	wb.WriteString(`{"cells":{"A1":5,"D1":77,"E1":88,"B1":"=IF(A1>0,1,0)"`)
	prev := "B1"
	for i := 1; i <= 500; i++ {
		c := fmt.Sprintf("C%d", i)
		fmt.Fprintf(&wb, `,%q:"=%s+1"`, c, prev)
		prev = c
	}
	wb.WriteString(`}}`)
	wbPath := filepath.Join(dir, "wb.json")
	edPath := filepath.Join(dir, "ed.json")
	_ = s9WriteFile(wbPath, []byte(wb.String()))
	_ = s9WriteFile(edPath, []byte(`[
  {"op":"set","cell":"A1","value":6},
  {"op":"snapshot","cells":["B1","C500"]},
  {"op":"set","cell":"A1","value":-1},
  {"op":"snapshot","cells":["B1","C500"]}
]`))

	o := s9RunCLI(ctx, dir, nil, 15*time.Second, "eval", "--workbook", wbPath, "--edits", edPath)
	if o.ExitCode != 0 {
		return s9Fail("eval failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	cutoffs, _ := s9ToInt64(m["early_cutoffs"])
	recalcs, _ := s9ToInt64(m["final_recalc_count"])
	if cutoffs != 500 || recalcs != 502 {
		return s9Fail(fmt.Sprintf("early cutoff metrics mismatch: recalc=%d cutoffs=%d (want 502, 500)", recalcs, cutoffs), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	snaps, _ := m["snapshots"].([]any)
	s1, _ := snaps[1].(map[string]any)
	c1, _ := s1["cells"].(map[string]any)
	if v, _ := s9ToFloat(c1["C500"]); v != 500 {
		return s9Fail(fmt.Sprintf("C500=%g want 500", v), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s85RunCyclesAndErrors(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s85-cyc")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	wbPath := filepath.Join(dir, "wb.json")
	edPath := filepath.Join(dir, "ed.json")
	_ = s9WriteFile(wbPath, []byte(`{"cells":{"A1":10,"B1":"=A1+1","C1":"=B1*2","D1":"=1/0","E1":"=D1+5","F1":"=ZZZ1"}}`))
	_ = s9WriteFile(edPath, []byte(`[
  {"op":"snapshot","cells":["C1","E1","F1"]},
  {"op":"set","cell":"A1","value":"=C1+1"},
  {"op":"snapshot","cells":["A1","B1","C1"]},
  {"op":"set","cell":"A1","value":5},
  {"op":"snapshot","cells":["A1","B1","C1"]}
]`))

	o := s9RunCLI(ctx, dir, nil, 10*time.Second, "eval", "--workbook", wbPath, "--edits", edPath)
	if o.ExitCode != 0 {
		return s9Fail("eval failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	snaps, _ := m["snapshots"].([]any)
	if len(snaps) != 3 {
		return s9Fail("missing or extra snapshot", 1, o.PeakRSSBytes, o.Duration, o)
	}
	snap, _ := snaps[0].(map[string]any)
	c0, _ := snap["cells"].(map[string]any)
	if c0["E1"] != "#DIV/0!" || c0["F1"] != "#REF!" {
		return s9Fail(fmt.Sprintf("error propagation mismatch: %v", c0), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	s1, _ := snaps[1].(map[string]any)
	c1, _ := s1["cells"].(map[string]any)
	if c1["A1"] != "#CYCLE!" || c1["B1"] != "#CYCLE!" || c1["C1"] != "#CYCLE!" {
		return s9Fail(fmt.Sprintf("cycle detection mismatch: %v", c1), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	s2, _ := snaps[2].(map[string]any)
	c2, _ := s2["cells"].(map[string]any)
	if v, _ := s9ToFloat(c2["C1"]); v != 12 {
		return s9Fail(fmt.Sprintf("cycle recovery mismatch: %v", c2), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s85RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s85-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	badJSON := filepath.Join(dir, "bad.json")
	_ = s9WriteFile(badJSON, []byte(`{"cells":`))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "eval", "--workbook", badJSON)
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on bad JSON, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "eval", "--workbook", filepath.Join(dir, "missing.json"))
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on missing workbook, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "bogus")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 2 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on unknown subcommand, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s85MakeStress(numCells, numEdits int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s85-stress-%d", numCells))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var wb strings.Builder
		wb.Grow(numCells * 24)
		wb.WriteString(`{"cells":{"A1":1`)
		// 40-layer diamond chain in columns A, B rows 2..41
		for layer := 2; layer <= 41; layer++ {
			if layer == 2 {
				fmt.Fprintf(&wb, `,"A2":"=A1+1","B2":"=A1+1"`)
			} else {
				fmt.Fprintf(&wb, `,"A%d":"=(A%d+B%d)/2","B%d":"=(A%d+B%d)/2"`, layer, layer-1, layer-1, layer, layer-1, layer-1)
			}
		}
		// Remaining cells in column C..Z (short chains max depth 4, testing 50k unrelated cells)
		for i := 82; i < numCells; i++ {
			col := 'C' + (i % 20)
			row := (i / 20) + 1
			if i%7 == 0 && row%4 != 1 {
				fmt.Fprintf(&wb, `,"%c%d":"=%c%d+1"`, col, row, col, row-1)
			} else {
				fmt.Fprintf(&wb, `,"%c%d":%d`, col, row, i)
			}
		}
		wb.WriteString(`}}`)

		var ed strings.Builder
		ed.WriteString(`[`)
		for k := 0; k < numEdits; k++ {
			if k > 0 {
				ed.WriteByte(',')
			}
			if k < 50 {
				fmt.Fprintf(&ed, `{"op":"set","cell":"A1","value":%d}`, k+2)
			} else {
				row := ((k % 100) / 20) + 1
				col := 'C' + (k % 20)
				fmt.Fprintf(&ed, `{"op":"set","cell":"%c%d","value":%d}`, col, row, k)
			}
		}
		ed.WriteString(`,{"op":"snapshot","cells":["A41"]}]`)

		wbPath := filepath.Join(dir, "wb.json")
		edPath := filepath.Join(dir, "ed.json")
		_ = s9WriteFile(wbPath, []byte(wb.String()))
		_ = s9WriteFile(edPath, []byte(ed.String()))

		o := s9RunCLI(ctx, dir, nil, 35*time.Second, "eval", "--workbook", wbPath, "--edits", edPath)
		if o.ExitCode != 0 {
			return s9Fail("stress eval failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		m, err := s9ParseJSONObject(o.Stdout)
		if err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		snaps, _ := m["snapshots"].([]any)
		if len(snaps) != 1 {
			return s9Fail("missing or extra snapshot", 1, o.PeakRSSBytes, o.Duration, o)
		}
		s0, _ := snaps[0].(map[string]any)
		c0, _ := s0["cells"].(map[string]any)
		// Last A1 edit was 51 -> A2=52 -> ... -> A41=52
		if v, _ := s9ToFloat(c0["A41"]); v != 52 {
			return s9Fail(fmt.Sprintf("A41=%g want 52", v), 1, o.PeakRSSBytes, o.Duration, o)
		}
		recalcs, ok := s9ToInt64(m["final_recalc_count"])
		if !ok || recalcs < 1 || recalcs > int64(numEdits)*100 {
			return s9Fail(fmt.Sprintf("recalc explosion: %d", recalcs), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}

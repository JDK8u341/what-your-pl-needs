package suites

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite19ErrDiag() ChallengeSuite {
	return ChallengeSuite{
		ID:              19,
		Slug:            "errdiag",
		Title:           "Source-Span Diagnostic Renderer & SARIF Exporter",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-02", "DP-04"},
		Reuses:          []int{2, 6, 11, 12, 18},
		Cases:           buildCases19ErrDiag,
	}
}

func buildCases19ErrDiag() []TestCase {
	smokeSrc := []byte("let x = 1 + true\n")
	smokeDiag := []byte(`{
		"file": "test.ml",
		"diagnostics": [{
			"severity": "error",
			"code": "E0308",
			"message": "mismatched types",
			"note": "cannot add Int and Bool",
			"spans": [{"start": 12, "end": 16, "label": "expected Int", "primary": true}]
		}]
	}`)
	smokeTextWant := []byte(
		"error[E0308]: mismatched types\n" +
			" --> test.ml:1:13\n" +
			"  |\n" +
			"1 | let x = 1 + true\n" +
			"  |             ^^^^ expected Int\n" +
			"  = note: cannot add Int and Bool\n",
	)
	smokeJSONDiag := []byte(`{
		"file": "test.ml",
		"diagnostics": [{
			"severity": "error",
			"code": "E0308",
			"message": "mismatched types",
			"spans": [{"start": 12, "end": 16, "label": "expected Int", "primary": true}]
		}]
	}`)
	smokeJSONWant := `{
		"file": "test.ml",
		"diagnostics": [{
			"severity": "error",
			"code": "E0308",
			"message": "mismatched types",
			"spans": [{
				"start": 12, "end": 16, "primary": true, "label": "expected Int",
				"start_line": 1, "start_col": 13, "start_visual_col": 12,
				"end_line": 1, "end_col": 17, "end_visual_col": 16
			}]
		}]
	}`

	// Worked example from SPEC.md: "\tlet 变量 = \"hi\"\r\n"
	cjkTabSrc := []byte("\tlet 变量 = \"hi\"\r\n")
	cjkTabDiag := []byte(`{
		"file": "example.ml",
		"diagnostics": [{
			"severity": "error",
			"code": "E0308",
			"message": "mismatched types",
			"spans": [{"start": 14, "end": 18, "label": "expected Int", "primary": true}]
		}]
	}`)
	cjkTab4Want := []byte(
		"error[E0308]: mismatched types\n" +
			" --> example.ml:1:11\n" +
			"  |\n" +
			"1 |     let 变量 = \"hi\"\n" +
			"  |                ^^^^ expected Int\n",
	)
	cjkTab8Want := []byte(
		"error[E0308]: mismatched types\n" +
			" --> example.ml:1:11\n" +
			"  |\n" +
			"1 |         let 变量 = \"hi\"\n" +
			"  |                    ^^^^ expected Int\n",
	)

	// Combining mark + Emoji ZWJ + CRLF alignment
	zwjSrc := "e\u0301 \U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466 X\r\n"
	xOff := strings.IndexByte(zwjSrc, 'X') // byte 30
	zwjDiag := []byte(fmt.Sprintf(`{
		"file": "uni.ml",
		"diagnostics": [{
			"severity": "warning",
			"message": "unused",
			"spans": [{"start": %d, "end": %d, "label": "here", "primary": true}]
		}]
	}`, xOff, xOff+1))
	zwjWant := []byte(
		"warning: unused\n" +
			" --> uni.ml:1:12\n" +
			"  |\n" +
			"1 | e\u0301 \U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466 X\n" +
			"  |      ^ here\n",
	)

	// Overlapping + 3-line multiline + non-adjacent "..." gap + gutter rollover (line 9 -> line 10)
	multiLines := []string{
		"fn demo() {",       // L1
		"  let a = 1",       // L2
		"  let b = 2",       // L3
		"  let c = 3",       // L4
		"  let d = 4",       // L5
		"  let e = 5",       // L6
		"  let f = 6",       // L7
		"  let g = 7",       // L8
		"  let h = 8",       // L9
		"  let res = a + b", // L10
		"}",                 // L11
	}
	multiSrc := strings.Join(multiLines, "\n") + "\n"
	lineStart := func(l1 int) int {
		off := 0
		for i := 0; i < l1-1; i++ {
			off += len(multiLines[i]) + 1
		}
		return off
	}
	// Multi-line span from L2 col 2 ("let a = 1") to L4 end ("  let c = 3")
	mlStart := lineStart(2) + 2
	mlEnd := lineStart(4) + len(multiLines[3])
	// Overlapping spans on L10: primary "a + b" (col 12..17), secondary "res = a + b" (col 6..17)
	ovSecStart := lineStart(10) + 6
	ovSecEnd := lineStart(10) + 17
	ovPriStart := lineStart(10) + 12
	ovPriEnd := lineStart(10) + 17
	multiDiag := []byte(fmt.Sprintf(`{
		"file": "multi.ml",
		"diagnostics": [{
			"severity": "error",
			"code": "E100",
			"message": "bad expr",
			"spans": [
				{"start": %d, "end": %d, "label": "conflict here", "primary": true},
				{"start": %d, "end": %d, "label": "outer binding", "primary": false},
				{"start": %d, "end": %d, "label": "defined across lines", "primary": false}
			]
		}]
	}`, ovPriStart, ovPriEnd, ovSecStart, ovSecEnd, mlStart, mlEnd))

	multiWant := []byte(
		"error[E100]: bad expr\n" +
			"  --> multi.ml:10:13\n" +
			"   |\n" +
			" 2 |   let a = 1\n" +
			"   |   ---------\n" +
			" 3 |   let b = 2\n" +
			"   | -----------\n" +
			" 4 |   let c = 3\n" +
			"   | ----------- defined across lines\n" +
			"   ...\n" +
			"10 |   let res = a + b\n" +
			"   |       ----------- outer binding\n" +
			"   |             ^^^^^ conflict here\n",
	)

	// SARIF 2.1.0 conformance test
	sarifSrc := []byte("let x = 1\nlet y = x\n")
	sarifDiag := []byte(`{
		"file": "app.ml",
		"diagnostics": [
			{
				"severity": "error",
				"code": "E001",
				"message": "bad use",
				"spans": [
					{"start": 18, "end": 19, "label": "used here", "primary": true},
					{"start": 4, "end": 5, "label": "defined here", "primary": false}
				]
			},
			{
				"severity": "info",
				"message": "hint msg",
				"spans": [
					{"start": 0, "end": 3, "label": "keyword", "primary": true}
				]
			}
		]
	}`)
	sarifWant := `{
		"$schema": "https://json.schemastore.org/sarif-2.1.0.json",
		"version": "2.1.0",
		"runs": [{
			"tool": {"driver": {"name": "errdiag"}},
			"results": [
				{
					"ruleId": "E001",
					"level": "error",
					"message": {"text": "bad use"},
					"locations": [{
						"physicalLocation": {
							"artifactLocation": {"uri": "app.ml"},
							"region": {
								"startLine": 2, "startColumn": 9,
								"endLine": 2, "endColumn": 10,
								"byteOffset": 18, "byteLength": 1
							}
						}
					}],
					"relatedLocations": [{
						"id": 1,
						"message": {"text": "defined here"},
						"physicalLocation": {
							"artifactLocation": {"uri": "app.ml"},
							"region": {
								"startLine": 1, "startColumn": 5,
								"endLine": 1, "endColumn": 6,
								"byteOffset": 4, "byteLength": 1
							}
						}
					}]
				},
				{
					"level": "note",
					"message": {"text": "hint msg"},
					"locations": [{
						"physicalLocation": {
							"artifactLocation": {"uri": "app.ml"},
							"region": {
								"startLine": 1, "startColumn": 1,
								"endLine": 1, "endColumn": 4,
								"byteOffset": 0, "byteLength": 3
							}
						}
					}]
				}
			]
		}]
	}`

	// Gate 2 Stress: 50,000-line source file + N=500 vs 10N=5,000 scattered diagnostics.
	const totalSrcLines = 50_000
	const stressLineLen = 20 // "let v00000 = 123456\n" = 20 bytes exact!
	setupStressFiles := func(numDiags int) func(dir string) error {
		return func(dir string) error {
			sf, err := os.Create(filepath.Join(dir, "big.src"))
			if err != nil {
				return err
			}
			sbw := bufio.NewWriterSize(sf, 64*1024)
			for i := 0; i < totalSrcLines; i++ {
				_, _ = fmt.Fprintf(sbw, "let v%05d = 123456\n", i)
			}
			if err := sbw.Flush(); err != nil {
				_ = sf.Close()
				return err
			}
			if err := sf.Close(); err != nil {
				return err
			}

			df, err := os.Create(filepath.Join(dir, "diags.json"))
			if err != nil {
				return err
			}
			dbw := bufio.NewWriterSize(df, 64*1024)
			_, _ = dbw.WriteString(`{"file":"big.src","diagnostics":[`)
			step := totalSrcLines / numDiags
			for i := 0; i < numDiags; i++ {
				if i > 0 {
					_ = dbw.WriteByte(',')
				}
				lineIdx := i * step
				off := lineIdx*stressLineLen + 13 // points to "123456"
				_, _ = fmt.Fprintf(dbw, `{"severity":"error","code":"E1","message":"m","spans":[{"start":%d,"end":%d,"primary":true}]}`, off, off+6)
			}
			_, _ = dbw.WriteString("]}\n")
			if err := dbw.Flush(); err != nil {
				_ = df.Close()
				return err
			}
			return df.Close()
		}
	}
	verifyStressJSON := func(numDiags int) oracle.Oracle {
		step := totalSrcLines / numDiags
		return oracle.CustomFunc{
			Label: fmt.Sprintf("errdiag-stress-%d", numDiags),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
				}
				var out struct {
					File        string
					Diagnostics []struct {
						Code, Severity, Message string
						Spans                   []struct {
							Start, End  int
							Primary     bool
							StartLine   int `json:"start_line"`
							EndLine     int `json:"end_line"`
							StartCol    int `json:"start_col"`
							EndCol      int `json:"end_col"`
							StartVisual int `json:"start_visual_col"`
							EndVisual   int `json:"end_visual_col"`
						}
					}
				}
				if err := json.Unmarshal(act.Stdout, &out); err != nil || out.File != "big.src" || len(out.Diagnostics) != numDiags {
					return oracle.Result{Message: "invalid diagnostics report"}
				}
				for i, d := range out.Diagnostics {
					if len(d.Spans) != 1 || d.Severity != "error" || d.Code != "E1" || d.Message != "m" {
						return oracle.Result{Message: fmt.Sprintf("invalid diagnostic %d", i)}
					}
					sp := d.Spans[0]
					line := i*step + 1
					off := (line-1)*stressLineLen + 13
					if !sp.Primary || sp.Start != off || sp.End != off+6 || sp.StartLine != line || sp.EndLine != line || sp.StartCol != 14 || sp.EndCol != 20 || sp.StartVisual != 13 || sp.EndVisual != 19 {
						return oracle.Result{Message: fmt.Sprintf("incorrect projection for diagnostic %d: %+v", i, sp)}
					}
				}
				return oracle.Result{Passed: true, Message: "ok"}
			},
		}
	}

	return []TestCase{
		{
			Name:        "smoke_single_span_plain",
			Category:    CategorySmoke,
			Description: "Single-line ASCII diagnostic rendered in --format text --color never",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--format", "text", "--color", "never"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Oracle: oracle.ExactBytes{Expected: smokeTextWant, WantExit: 0},
		},
		{
			Name:        "smoke_single_span_json",
			Category:    CategorySmoke,
			Description: "Resolved geometry JSON output (--format json)",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--format", "json"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeJSONDiag},
			},
			Oracle: oracle.CanonicalJSON{ExpectedJSON: smokeJSONWant, WantExit: 0},
		},
		{
			Name:        "cjk_tab4_crlf_alignment",
			Category:    CategoryConformance,
			Description: "SPEC worked example: Tab (width 4) + CJK double-width + CRLF exact caret column",
			Argv:        []string{"--source", "example.ml", "--diag", "diag.json", "--color", "never", "--tab-width", "4"},
			Fixtures: []FixtureFile{
				{RelPath: "example.ml", Content: cjkTabSrc},
				{RelPath: "diag.json", Content: cjkTabDiag},
			},
			Oracle: oracle.ExactBytes{Expected: cjkTab4Want, WantExit: 0},
		},
		{
			Name:        "cjk_tab8_alignment",
			Category:    CategoryConformance,
			Description: "Same CJK+Tab source rendered with --tab-width 8 shifts visual column by +4",
			Argv:        []string{"--source", "example.ml", "--diag", "diag.json", "--color", "never", "--tab-width", "8"},
			Fixtures: []FixtureFile{
				{RelPath: "example.ml", Content: cjkTabSrc},
				{RelPath: "diag.json", Content: cjkTabDiag},
			},
			Oracle: oracle.ExactBytes{Expected: cjkTab8Want, WantExit: 0},
		},
		{
			Name:        "combining_zwj_alignment",
			Category:    CategoryConformance,
			Description: "Combining mark e+U+0301 and 25-byte Emoji ZWJ align caret at exact visual column 5",
			Argv:        []string{"--source", "uni.ml", "--diag", "diag.json", "--color", "never"},
			Fixtures: []FixtureFile{
				{RelPath: "uni.ml", Content: []byte(zwjSrc)},
				{RelPath: "diag.json", Content: zwjDiag},
			},
			Oracle: oracle.ExactBytes{Expected: zwjWant, WantExit: 0},
		},
		{
			Name:        "overlapping_and_multiline_spans",
			Category:    CategoryConformance,
			Description: "Overlapping spans, 3-line span with label on end line only, '...' gap, and gutter width rollover",
			Argv:        []string{"--source", "multi.ml", "--diag", "diag.json", "--color", "never"},
			Fixtures: []FixtureFile{
				{RelPath: "multi.ml", Content: []byte(multiSrc)},
				{RelPath: "diag.json", Content: multiDiag},
			},
			Oracle: oracle.ExactBytes{Expected: multiWant, WantExit: 0},
		},
		{
			Name:        "eof_zero_width_no_nl",
			Category:    CategoryConformance,
			Description: "Zero-width EOF span on file without trailing newline",
			Argv:        []string{"--source", "eof.ml", "--diag", "-", "--color", "never"},
			Fixtures:    []FixtureFile{{RelPath: "eof.ml", Content: []byte("abc")}},
			Stdin:       []byte(`{"file":"eof.ml","diagnostics":[{"severity":"error","message":"unexpected EOF","spans":[{"start":3,"end":3,"label":"expected ';'","primary":true}]}]}`),
			Oracle: oracle.ExactBytes{
				Expected: []byte("error: unexpected EOF\n --> eof.ml:1:4\n  |\n1 | abc\n  |    ^ expected ';'\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "eof_zero_width_with_nl_json",
			Category:    CategoryConformance,
			Description: "Zero-width EOF span after trailing newline projects to line 2 col 1",
			Argv:        []string{"--source", "eof.ml", "--diag", "-", "--format", "json"},
			Fixtures:    []FixtureFile{{RelPath: "eof.ml", Content: []byte("abc\n")}},
			Stdin:       []byte(`{"file":"eof.ml","diagnostics":[{"severity":"error","message":"unexpected EOF","spans":[{"start":4,"end":4,"label":"eof","primary":true}]}]}`),
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{"file":"eof.ml","diagnostics":[{"severity":"error","message":"unexpected EOF","spans":[{"start":4,"end":4,"primary":true,"label":"eof","start_line":2,"start_col":1,"start_visual_col":0,"end_line":2,"end_col":1,"end_visual_col":0}]}]}`,
				WantExit:     0,
			},
		},
		{
			Name:        "color_always_overrides_no_color",
			Category:    CategoryConformance,
			Description: "--color always emits ANSI SGR codes even when NO_COLOR=1 is set",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--color", "always"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Env: map[string]string{"NO_COLOR": "1"},
			Oracle: oracle.CustomFunc{
				Label: "errdiag-ansi-present",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode)}
					}
					s := string(act.Stdout)
					if !strings.Contains(s, "\x1b[1;31m") || !strings.Contains(s, "\x1b[1;34m") || !strings.Contains(s, "\x1b[0m") {
						return oracle.Result{Passed: false, Message: "missing expected ANSI SGR color sequences", Actual: s}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "color_auto_respects_no_color_and_force_color",
			Category:    CategoryConformance,
			Description: "--color auto emits ANSI under FORCE_COLOR=1 (unset NO_COLOR) and plain text when NO_COLOR=1",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--color", "auto"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Env:    map[string]string{"FORCE_COLOR": "1", "NO_COLOR": "1"},
			Oracle: oracle.ExactBytes{Expected: smokeTextWant, WantExit: 0},
		},
		{
			Name:        "color_auto_force_color",
			Category:    CategoryConformance,
			Description: "--color auto emits ANSI SGR when FORCE_COLOR=1 and NO_COLOR is unset",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--color", "auto"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Env:      map[string]string{"FORCE_COLOR": "1"},
			UnsetEnv: []string{"NO_COLOR"},
			Oracle: oracle.CustomFunc{
				Label: "errdiag-force-color",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode)}
					}
					if !strings.Contains(string(act.Stdout), "\x1b[1;31m") {
						return oracle.Result{Passed: false, Message: "expected ANSI SGR under FORCE_COLOR=1", Actual: string(act.Stdout)}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "sarif_210_export",
			Category:    CategoryConformance,
			Description: "OASIS SARIF 2.1.0 output with primary locations, relatedLocations, and byteOffset/byteLength",
			Argv:        []string{"--source", "app.ml", "--diag", "diag.json", "--format", "sarif"},
			Fixtures: []FixtureFile{
				{RelPath: "app.ml", Content: sarifSrc},
				{RelPath: "diag.json", Content: sarifDiag},
			},
			Oracle: oracle.CustomFunc{
				Label: "SARIF210Canonical",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					// Normalize optional empty relatedLocations: [] to omitted so both valid SARIF styles pass.
					var doc map[string]any
					if err := json.Unmarshal(act.Stdout, &doc); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("invalid SARIF JSON: %v", err), Actual: string(act.Stdout)}
					}
					if runs, ok := doc["runs"].([]any); ok {
						for _, r := range runs {
							if rm, ok := r.(map[string]any); ok {
								if results, ok := rm["results"].([]any); ok {
									for _, res := range results {
										if resM, ok := res.(map[string]any); ok {
											if rl, ok := resM["relatedLocations"].([]any); ok && len(rl) == 0 {
												delete(resM, "relatedLocations")
											}
										}
									}
								}
							}
						}
					}
					norm, _ := json.Marshal(doc)
					return oracle.CanonicalJSON{ExpectedJSON: sarifWant, WantExit: 0}.Verify(oracle.Actual{Stdout: norm, ExitCode: 0})
				},
			},
		},
		{
			Name:        "invalid_span_start_gt_end",
			Category:    CategoryAdversarial,
			Description: "start > end exits 1",
			Argv:        []string{"--source", "test.ml", "--diag", "-"},
			Fixtures:    []FixtureFile{{RelPath: "test.ml", Content: smokeSrc}},
			Stdin:       []byte(`{"file":"test.ml","diagnostics":[{"severity":"error","message":"x","spans":[{"start":5,"end":3}]}]}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "invalid_span_oob",
			Category:    CategoryAdversarial,
			Description: "end > len(source) exits 1",
			Argv:        []string{"--source", "test.ml", "--diag", "-"},
			Fixtures:    []FixtureFile{{RelPath: "test.ml", Content: smokeSrc}},
			Stdin:       []byte(`{"file":"test.ml","diagnostics":[{"severity":"error","message":"x","spans":[{"start":0,"end":999}]}]}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "invalid_span_mid_utf8",
			Category:    CategoryAdversarial,
			Description: "Span offset landing on UTF-8 continuation byte exits 1",
			Argv:        []string{"--source", "example.ml", "--diag", "-"},
			Fixtures:    []FixtureFile{{RelPath: "example.ml", Content: cjkTabSrc}},
			// Byte 5 is start of 3-byte CJK '变'; byte 6 is a continuation byte!
			Stdin:  []byte(`{"file":"example.ml","diagnostics":[{"severity":"error","message":"x","spans":[{"start":6,"end":8}]}]}`),
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "invalid_empty_spans",
			Category:    CategoryAdversarial,
			Description: "Empty spans array exits 1",
			Argv:        []string{"--source", "test.ml", "--diag", "-"},
			Fixtures:    []FixtureFile{{RelPath: "test.ml", Content: smokeSrc}},
			Stdin:       []byte(`{"file":"test.ml","diagnostics":[{"severity":"error","message":"x","spans":[]}]}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_tab_width_zero",
			Category:    CategoryAdversarial,
			Description: "--tab-width 0 exits 2",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--tab-width", "0"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_unknown_format",
			Category:    CategoryAdversarial,
			Description: "Unknown --format value exits 2",
			Argv:        []string{"--source", "test.ml", "--diag", "diag.json", "--format", "xml"},
			Fixtures: []FixtureFile{
				{RelPath: "test.ml", Content: smokeSrc},
				{RelPath: "diag.json", Content: smokeDiag},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_large_source_diags",
			Category:    CategoryStress,
			Description: "50,000-line source file projecting N=500 vs 10N=5,000 scattered diagnostics in O(log L)",
			Argv:        []string{"--source", "big.src", "--diag", "diags.json", "--format", "json"},
			SetupFS:     setupStressFiles(5_000),
			Oracle:      verifyStressJSON(5_000),
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"--source", "big.src", "--diag", "diags.json", "--format", "json"},
					SmallSetupFS: setupStressFiles(500),
					SmallOracle:  verifyStressJSON(500),
					SmallTimeout: 30 * time.Second,
					MaxRatio:     25.0,
				},
			},
		},
	}
}

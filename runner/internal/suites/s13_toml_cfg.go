package suites

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite13TOMLCfg() ChallengeSuite {
	return ChallengeSuite{
		ID:              13,
		Slug:            "toml-cfg",
		Title:           "TOML v1.0 Codec & Layered Config Merger",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-04", "DP-13"},
		Reuses:          []int{2, 5, 11, 12},
		Cases:           buildCases13TOMLCfg,
	}
}

// tomlTaggedJSONOracle compares toml-test v1.0 tagged JSON semantically, handling
// numeric float equivalence (incl. inf / -inf / nan) as required by toml-test.
func tomlTaggedJSONOracle(wantJSON string) oracle.Oracle {
	return oracle.CustomFunc{
		Label: "TOMLTaggedJSON",
		Fn: func(act oracle.Actual) oracle.Result {
			if act.ExitCode != 0 {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("exit code mismatch: want 0, got %d", act.ExitCode),
					Expected: wantJSON,
					Actual:   fmt.Sprintf("exit=%d stderr=%q stdout=%q", act.ExitCode, string(act.Stderr), string(act.Stdout)),
				}
			}
			if err := compareTOMLTaggedJSON([]byte(wantJSON), act.Stdout); err != nil {
				return oracle.Result{
					Passed:   false,
					Message:  err.Error(),
					Expected: wantJSON,
					Actual:   string(act.Stdout),
				}
			}
			return oracle.Result{Passed: true, Message: "ok"}
		},
	}
}

func compareTOMLTaggedJSON(wantRaw, gotRaw []byte) error {
	var want, got any
	if err := json.Unmarshal(wantRaw, &want); err != nil {
		return fmt.Errorf("invalid expected tagged JSON: %w", err)
	}
	if err := json.Unmarshal(gotRaw, &got); err != nil {
		return fmt.Errorf("stdout is not valid JSON: %w", err)
	}
	return diffTOMLTagged("$", want, got)
}

func diffTOMLTagged(path string, want, got any) error {
	wm, wObj := want.(map[string]any)
	gm, gObj := got.(map[string]any)
	if wObj && gObj {
		// Check if this object is a tagged leaf: {"type": "...", "value": "..."}
		wType, wHasType := wm["type"].(string)
		wVal, wHasVal := wm["value"].(string)
		if wHasType && wHasVal && len(wm) == 2 {
			gType, gHasType := gm["type"].(string)
			gVal, gHasVal := gm["value"].(string)
			if !gHasType || !gHasVal || len(gm) != 2 {
				return fmt.Errorf("%s: want tagged %q value, got %v", path, wType, gm)
			}
			if wType != gType {
				return fmt.Errorf("%s: type mismatch: want %q, got %q", path, wType, gType)
			}
			if wType == "float" {
				if !tomlFloatStringsEqual(wVal, gVal) {
					return fmt.Errorf("%s: float value mismatch: want %q, got %q", path, wVal, gVal)
				}
				return nil
			}
			if wVal != gVal {
				return fmt.Errorf("%s (%s): want %q, got %q", path, wType, wVal, gVal)
			}
			return nil
		}

		keys := make([]string, 0, len(wm))
		for k := range wm {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			gv, ok := gm[k]
			if !ok {
				return fmt.Errorf("%s.%s: missing key", path, k)
			}
			if err := diffTOMLTagged(path+"."+k, wm[k], gv); err != nil {
				return err
			}
		}
		if len(gm) != len(wm) {
			return fmt.Errorf("%s: key count mismatch: want %d, got %d", path, len(wm), len(gm))
		}
		return nil
	}

	wa, wArr := want.([]any)
	ga, gArr := got.([]any)
	if wArr && gArr {
		if len(wa) != len(ga) {
			return fmt.Errorf("%s: array len mismatch: want %d, got %d", path, len(wa), len(ga))
		}
		for i := range wa {
			if err := diffTOMLTagged(fmt.Sprintf("%s[%d]", path, i), wa[i], ga[i]); err != nil {
				return err
			}
		}
		return nil
	}

	return fmt.Errorf("%s: type mismatch: want %T, got %T", path, want, got)
}

func tomlFloatStringsEqual(a, b string) bool {
	if a == b {
		return true
	}
	fa, okA := parseTOMLFloat(a)
	fb, okB := parseTOMLFloat(b)
	if !okA || !okB {
		return false
	}
	if math.IsNaN(fa) {
		return math.IsNaN(fb)
	}
	if math.IsInf(fa, 0) || math.IsInf(fb, 0) {
		return fa == fb
	}
	diff := math.Abs(fa - fb)
	scale := math.Max(1.0, math.Max(math.Abs(fa), math.Abs(fb)))
	return diff <= 1e-12*scale
}

func parseTOMLFloat(s string) (float64, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "nan", "+nan", "-nan":
		return math.NaN(), true
	case "inf", "+inf":
		return math.Inf(1), true
	case "-inf":
		return math.Inf(-1), true
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func buildCases13TOMLCfg() []TestCase {
	allTypesTOML := []byte(`
str = "hello\nworld"
int_val = -42
flt_val = 3.14
flag = true
dt_off = 2024-02-29 12:34:56z
dt_loc = 2000-02-29t08:00:00.5
date_loc = 2024-02-29
time_loc = 07:32:00.125
arr = [1, 2]

[sub]
k = "v"
`)
	allTypesWant := `{
		"str": {"type": "string", "value": "hello\nworld"},
		"int_val": {"type": "integer", "value": "-42"},
		"flt_val": {"type": "float", "value": "3.14"},
		"flag": {"type": "bool", "value": "true"},
		"dt_off": {"type": "datetime", "value": "2024-02-29T12:34:56Z"},
		"dt_loc": {"type": "datetime-local", "value": "2000-02-29T08:00:00.5"},
		"date_loc": {"type": "date-local", "value": "2024-02-29"},
		"time_loc": {"type": "time-local", "value": "07:32:00.125"},
		"arr": [{"type": "integer", "value": "1"}, {"type": "integer", "value": "2"}],
		"sub": {"k": {"type": "string", "value": "v"}}
	}`

	stringsNumsTOML := []byte(`
ml_basic = """
The quick brown \
   fox jumps"""""
ml_lit = '''
raw\path\n'''''
uni = "\U0001F600"
hex = 0xdead_beef
oct = 0o755
bin = 0b1101_0110
big = 1_000_000
pos_inf = +inf
neg_inf = -inf
not_num = nan
`)
	stringsNumsWant := `{
		"ml_basic": {"type": "string", "value": "The quick brown fox jumps\"\""},
		"ml_lit": {"type": "string", "value": "raw\\path\\n''"},
		"uni": {"type": "string", "value": "` + "\U0001F600" + `"},
		"hex": {"type": "integer", "value": "3735928559"},
		"oct": {"type": "integer", "value": "493"},
		"bin": {"type": "integer", "value": "214"},
		"big": {"type": "integer", "value": "1000000"},
		"pos_inf": {"type": "float", "value": "inf"},
		"neg_inf": {"type": "float", "value": "-inf"},
		"not_num": {"type": "float", "value": "nan"}
	}`

	tablesArraysTOML := []byte(`
[a.b.c]
leaf = 1

# Defining implicit super-table [a.b] AFTER [a.b.c] is VALID in TOML v1.0!
[a.b]
parent = "ok"
x.y = true
inline = { p = 1, q = "two" }

[[products]]
name = "Hammer"
[[products.tags]]
label = "steel"
[[products.tags]]
label = "heavy"

[[products]]
name = "Nail"
`)
	tablesArraysWant := `{
		"a": {
			"b": {
				"c": {"leaf": {"type": "integer", "value": "1"}},
				"parent": {"type": "string", "value": "ok"},
				"x": {"y": {"type": "bool", "value": "true"}},
				"inline": {"p": {"type": "integer", "value": "1"}, "q": {"type": "string", "value": "two"}}
			}
		},
		"products": [
			{
				"name": {"type": "string", "value": "Hammer"},
				"tags": [
					{"label": {"type": "string", "value": "steel"}},
					{"label": {"type": "string", "value": "heavy"}}
				]
			},
			{
				"name": {"type": "string", "value": "Nail"}
			}
		]
	}`

	roundtripTaggedJSON := `{
		"a.dotted": {"type": "string", "value": "line1\n\"quoted\"\\end"},
		"flag": {"type": "bool", "value": "false"},
		"count": {"type": "integer", "value": "9001"},
		"pi": {"type": "float", "value": "3.14159"},
		"when": {"type": "datetime", "value": "2024-06-01T10:20:30Z"},
		"nested": {
			"hello world": {"type": "date-local", "value": "2024-06-01"},
			"items": [
				{"id": {"type": "integer", "value": "1"}},
				{"id": {"type": "integer", "value": "2"}}
			]
		}
	}`

	baseLayer := []byte(`
debug = false
[db]
host = "localhost"
port = 5432
tags = ["v1", "old"]
[obsolete]
a = 1
b = 2
`)
	overrideLayer := []byte(`
obsolete = "replaced-scalar"
[db]
tags = ["v2"]
`)

	// Stress generator: N=1,000 vs 10N=10,000 [[items]] entries + dotted keys.
	genStressTOML := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			for i := 0; i < n; i++ {
				if _, err := fmt.Fprintf(bw, "[[items]]\nmeta.id = %d\nmeta.tag = \"tag_%05d\"\nactive = true\n", i, i); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyStressDecoded := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			var doc struct {
				Items []struct {
					Meta struct {
						ID  struct{ Type, Value string } `json:"id"`
						Tag struct{ Type, Value string } `json:"tag"`
					} `json:"meta"`
					Active struct{ Type, Value string } `json:"active"`
				} `json:"items"`
			}
			d := json.NewDecoder(r)
			if err := d.Decode(&doc); err != nil {
				return fmt.Errorf("decode JSON failed: %w", err)
			}
			if len(doc.Items) != n {
				return fmt.Errorf("items len = %d, want %d", len(doc.Items), n)
			}
			for i, it := range doc.Items {
				if it.Meta.ID.Type != "integer" || it.Meta.ID.Value != strconv.Itoa(i) || it.Meta.Tag.Type != "string" || it.Meta.Tag.Value != fmt.Sprintf("tag_%05d", i) || it.Active.Type != "bool" || it.Active.Value != "true" {
					return fmt.Errorf("bad tagged item %d", i)
				}
			}
			if err := d.Decode(new(any)); err != io.EOF {
				return fmt.Errorf("trailing TOML-to-JSON output")
			}
			return nil
		}
	}

	cases := []TestCase{
		{
			Name:        "decode_all_types",
			Category:    CategorySmoke,
			Description: "Decode all 10 TOML v1.0 value types into toml-test tagged JSON",
			Argv:        []string{"decode"},
			Stdin:       allTypesTOML,
			Oracle:      tomlTaggedJSONOracle(allTypesWant),
		},
		{
			Name:        "strings_and_numbers",
			Category:    CategoryConformance,
			Description: "Multi-line basic/literal strings, \\U escape, hex/oct/bin ints, underscores, inf/-inf/nan",
			Argv:        []string{"decode"},
			Stdin:       stringsNumsTOML,
			Oracle:      tomlTaggedJSONOracle(stringsNumsWant),
		},
		{
			Name:        "tables_arrays_dotted",
			Category:    CategoryConformance,
			Description: "Implicit super-table promotion [a.b.c] then [a.b], nested [[products.tags]], dotted & inline tables",
			Argv:        []string{"decode"},
			Stdin:       tablesArraysTOML,
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: tablesArraysWant, WantExit: 0},
		},
		{
			Name:        "encode_roundtrip",
			Category:    CategoryConformance,
			Description: "encode tagged JSON -> TOML -> decode reproduces semantically identical tagged JSON",
			Argv:        []string{"encode"},
			Stdin:       []byte(roundtripTaggedJSON),
			Oracle: oracle.CustomFunc{
				Label: "TOMLEncodeDecodeRoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{
							Passed:   false,
							Message:  fmt.Sprintf("encode exited %d", act.ExitCode),
							Expected: "exit=0 valid TOML",
							Actual:   string(act.Stderr),
						}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "harness Invoke callback unavailable"}
					}
					decAct, err := act.Invoke([]string{"decode"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("decode invocation failed: %v", err), Actual: string(act.Stdout)}
					}
					if decAct.ExitCode != 0 {
						return oracle.Result{
							Passed:   false,
							Message:  fmt.Sprintf("decode of encoded TOML failed (exit %d): %s", decAct.ExitCode, strings.TrimSpace(string(decAct.Stderr))),
							Expected: "valid round-trip TOML",
							Actual:   string(act.Stdout),
						}
					}
					if err := compareTOMLTaggedJSON([]byte(roundtripTaggedJSON), decAct.Stdout); err != nil {
						return oracle.Result{
							Passed:   false,
							Message:  "round-trip mismatch: " + err.Error(),
							Expected: roundtripTaggedJSON,
							Actual:   string(decAct.Stdout),
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "layered_merge_provenance",
			Category:    CategoryConformance,
			Description: "Merge 2 TOML layers + APP__ env overrides + --set verifying deep merge, subtree replacement, and provenance",
			Argv:        []string{"merge", "--layer", "base=base.toml", "--layer", "override=override.toml", "--env-prefix", "WYPNAPP__", "--set", "debug=true"},
			Fixtures: []FixtureFile{
				{RelPath: "base.toml", Content: baseLayer},
				{RelPath: "override.toml", Content: overrideLayer},
			},
			Env: map[string]string{
				"WYPNAPP__DB__PORT": "5433",
			},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"config": {
						"debug": {"type": "bool", "value": "true"},
						"obsolete": {"type": "string", "value": "replaced-scalar"},
						"db": {
							"host": {"type": "string", "value": "localhost"},
							"port": {"type": "integer", "value": "5433"},
							"tags": [{"type": "string", "value": "v2"}]
						}
					},
					"provenance": {
						"debug": "cli",
						"obsolete": "override",
						"db.host": "base",
						"db.port": "env:WYPNAPP__DB__PORT",
						"db.tags": "override"
					}
				}`,
				WantExit: 0,
			},
		},
	}

	// Adversarial TOML v1.0 conflict & syntax invariants — all must exit 1.
	conflicts := []struct {
		name string
		toml string
	}{
		{"conflict_duplicate_key", "a = 1\na = 2\n"},
		{"conflict_duplicate_table", "[a]\nx = 1\n[a]\ny = 2\n"},
		{"conflict_dotted_then_header", "a.b = 1\n[a]\nc = 2\n"},
		{"conflict_extend_inline_table", "a = { x = 1 }\n[a.b]\ny = 2\n"},
		{"conflict_dotted_into_inline", "a = { x = 1 }\na.y = 2\n"},
		{"conflict_array_then_array_table", "a = []\n[[a]]\nx = 1\n"},
		{"invalid_multiline_inline_table", "a = {\n x = 1\n}\n"},
		{"invalid_inline_trailing_comma", "a = { x = 1, }\n"},
		{"invalid_double_underscore", "x = 1__0\n"},
		{"invalid_leading_zero_int", "x = 01\n"},
		{"invalid_non_leap_2023", "d = 2023-02-29\n"},
		{"invalid_non_leap_1900", "d = 1900-02-29\n"},
		{"invalid_surrogate_escape", "s = \"\\uD800\"\n"},
	}
	for _, c := range conflicts {
		cases = append(cases, TestCase{
			Name:        c.name,
			Category:    CategoryAdversarial,
			Description: "Reject invalid TOML v1.0 (" + c.name + ") with exit 1",
			Argv:        []string{"decode"},
			Stdin:       []byte(c.toml),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		})
	}

	cases = append(cases,
		TestCase{
			Name:        "bad_cli_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"bogus"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:           "stress_scaling_tables",
			Category:       CategoryStress,
			Description:    "TOML decode scaling over N=1,000 vs 10N=10,000 [[items]] with dotted keys",
			Argv:           []string{"decode"},
			StdinGen:       genStressTOML(10_000),
			StdoutConsumer: verifyStressDecoded(10_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 64 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"decode"},
					SmallStdinGen:       genStressTOML(1_000),
					SmallStdoutConsumer: verifyStressDecoded(1_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	)

	return cases
}

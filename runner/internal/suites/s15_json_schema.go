package suites

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite15JSONSchema() ChallengeSuite {
	return ChallengeSuite{
		ID:              15,
		Slug:            "json-schema",
		Title:           "JSON Schema Draft 2020-12 Core Validator",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-03", "DP-04", "DP-13"},
		Reuses:          []int{2, 5, 6, 11, 12, 14},
		Cases:           buildCases15JSONSchema,
	}
}

type schemaErrorExpect struct {
	InstanceLocation string
	KeywordLocPrefix string // Exact match unless PrefixMatch is true
	PrefixMatch      bool
	Keywords         []string // Any one of these keywords accepted (normally 1 exact keyword)
}

func schemaReportOracle(wantValid bool, wantErrs []schemaErrorExpect) oracle.Oracle {
	wantExit := 0
	if !wantValid {
		wantExit = 1
	}
	return oracle.CustomFunc{
		Label: "JSONSchemaReport",
		Fn: func(act oracle.Actual) oracle.Result {
			if act.ExitCode != wantExit {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", wantExit, act.ExitCode),
					Expected: fmt.Sprintf("exit=%d valid=%v", wantExit, wantValid),
					Actual:   fmt.Sprintf("exit=%d stdout=%q stderr=%q", act.ExitCode, string(act.Stdout), string(act.Stderr)),
				}
			}
			if !wantValid && len(strings.TrimSpace(string(act.Stderr))) == 0 {
				return oracle.Result{
					Passed:   false,
					Message:  "expected brief non-empty stderr on invalid instance",
					Expected: "non-empty stderr",
					Actual:   "(empty stderr)",
				}
			}
			var rep struct {
				Valid  bool `json:"valid"`
				Errors []struct {
					InstanceLocation string `json:"instanceLocation"`
					KeywordLocation  string `json:"keywordLocation"`
					Keyword          string `json:"keyword"`
					Message          string `json:"message"`
				} `json:"errors"`
			}
			if err := json.Unmarshal(act.Stdout, &rep); err != nil {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("stdout is not valid schema report JSON: %v", err),
					Expected: "valid JSON report",
					Actual:   string(act.Stdout),
				}
			}
			if rep.Valid != wantValid {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("valid = %v, want %v", rep.Valid, wantValid),
					Expected: fmt.Sprintf("valid=%v", wantValid),
					Actual:   string(act.Stdout),
				}
			}
			// Verify deterministic ascending sort by (instanceLocation, keywordLocation, keyword).
			for i := 1; i < len(rep.Errors); i++ {
				a, b := rep.Errors[i-1], rep.Errors[i]
				cmp := strings.Compare(a.InstanceLocation, b.InstanceLocation)
				if cmp == 0 {
					cmp = strings.Compare(a.KeywordLocation, b.KeywordLocation)
				}
				if cmp == 0 {
					cmp = strings.Compare(a.Keyword, b.Keyword)
				}
				if cmp > 0 {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("errors not sorted at index %d: (%q,%q,%q) > (%q,%q,%q)", i, a.InstanceLocation, a.KeywordLocation, a.Keyword, b.InstanceLocation, b.KeywordLocation, b.Keyword),
						Expected: "sorted errors array",
						Actual:   string(act.Stdout),
					}
				}
			}
			if len(rep.Errors) != len(wantErrs) {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("error count = %d, want %d", len(rep.Errors), len(wantErrs)),
					Expected: fmt.Sprintf("%+v", wantErrs),
					Actual:   string(act.Stdout),
				}
			}
			for i, w := range wantErrs {
				g := rep.Errors[i]
				if strings.TrimSpace(g.Message) == "" {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("errors[%d] has empty message", i), Actual: string(act.Stdout)}
				}
				if g.InstanceLocation != w.InstanceLocation {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("errors[%d].instanceLocation = %q, want %q", i, g.InstanceLocation, w.InstanceLocation),
						Expected: fmt.Sprintf("%+v", wantErrs),
						Actual:   string(act.Stdout),
					}
				}
				locOK := g.KeywordLocation == w.KeywordLocPrefix
				if w.PrefixMatch {
					locOK = strings.HasPrefix(g.KeywordLocation, w.KeywordLocPrefix)
				}
				if !locOK {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("errors[%d].keywordLocation = %q, want %q", i, g.KeywordLocation, w.KeywordLocPrefix),
						Expected: fmt.Sprintf("%+v", wantErrs),
						Actual:   string(act.Stdout),
					}
				}
				kwOK := false
				for _, kw := range w.Keywords {
					if g.Keyword == kw {
						kwOK = true
						break
					}
				}
				if !kwOK {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("errors[%d].keyword = %q, want one of %v", i, g.Keyword, w.Keywords),
						Expected: fmt.Sprintf("%+v", wantErrs),
						Actual:   string(act.Stdout),
					}
				}
			}
			return oracle.Result{Passed: true, Message: "ok"}
		},
	}
}

func buildCases15JSONSchema() []TestCase {
	basicObjSchema := []byte(`{
		"type": "object",
		"required": ["name", "age"],
		"properties": {
			"name": {"type": "string"},
			"age": {"type": "integer", "minimum": 0}
		}
	}`)

	typesNumericUnicodeSchema := []byte(`{
		"type": "object",
		"properties": {
			"int_from_float": {"type": "integer"},
			"not_bool_num": {"type": "number"},
			"step": {"type": "number", "multipleOf": 0.1},
			"emoji_str": {"type": "string", "minLength": 2, "maxLength": 2},
			"fixed": {"const": {"a": 1, "b": 2}},
			"choice": {"enum": ["red", 10]}
		}
	}`)

	arraysObjectsSchema := []byte(`{
		"type": "object",
		"properties": {
			"tuple": {
				"type": "array",
				"prefixItems": [{"type": "string"}, {"type": "integer"}],
				"items": {"type": "boolean"}
			},
			"uniq": {"type": "array", "uniqueItems": true},
			"has": {"type": "array", "contains": {"type": "integer", "minimum": 10}, "minContains": 2, "maxContains": 3},
			"card": {"type": "string"},
			"billing": {"type": "string"}
		},
		"additionalProperties": false,
		"dependentRequired": {"card": ["billing"]}
	}`)

	combinatorsSchema := []byte(`{
		"allOf": [
			{"type": "object"},
			{
				"if": {"properties": {"kind": {"const": "pro"}}, "required": ["kind"]},
				"then": {"required": ["seat_count"], "properties": {"seat_count": {"type": "integer", "minimum": 1}}},
				"else": {"properties": {"free_tier": {"const": true}}}
			}
		],
		"properties": {
			"any": {"anyOf": [{"type": "string"}, {"type": "integer"}]},
			"one": {"oneOf": [{"type": "integer", "multipleOf": 2}, {"type": "integer", "multipleOf": 3}]},
			"ban": {"not": {"const": "forbidden"}}
		}
	}`)

	recursiveNodeSchema := []byte(`{
		"$ref": "#/$defs/node",
		"$defs": {
			"node": {
				"type": "object",
				"required": ["val"],
				"properties": {
					"val": {"type": "integer", "minimum": 0},
					"next": {"$ref": "#/$defs/node"}
				}
			}
		}
	}`)

	multiErrorSchema := []byte(`{
		"type": "object",
		"required": ["a", "b"],
		"properties": {
			"c": {"type": "integer", "minimum": 10, "maximum": 20},
			"d": {"type": "string", "minLength": 3},
			"arr": {"type": "array", "items": {"type": "integer"}}
		}
	}`)

	mutualCycleSchema := []byte(`{
		"$ref": "#/$defs/a",
		"$defs": {
			"a": {"$ref": "#/$defs/b"},
			"b": {"$ref": "#/$defs/a"}
		}
	}`)

	// Gate 2 Stress 1: 1,500-deep recursive linked-list JSON with invalid leaf at depth 1,500.
	const deepDepth = 1500
	genDeepTree := func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64*1024)
		for i := 0; i < deepDepth; i++ {
			if _, err := fmt.Fprintf(bw, `{"val":%d,"next":`, i); err != nil {
				return err
			}
		}
		if _, err := bw.WriteString(`{"val":"BAD"}`); err != nil {
			return err
		}
		for i := 0; i < deepDepth; i++ {
			if err := bw.WriteByte('}'); err != nil {
				return err
			}
		}
		return bw.Flush()
	}
	deepLeafLoc := strings.Repeat("/next", deepDepth) + "/val"

	// Gate 2 Stress 2: Array of N=2,000 vs 10N=20,000 objects validated against multi-keyword schema.
	scalingSchema := []byte(`{
		"type": "array",
		"items": {
			"allOf": [
				{
					"type": "object",
					"required": ["id", "role", "score"],
					"properties": {
						"id": {"type": "integer", "minimum": 0},
						"role": {"enum": ["admin", "user", "guest"]},
						"score": {"type": "number", "minimum": 0, "maximum": 100},
						"level": {"type": "integer", "minimum": 1}
					},
					"additionalProperties": false
				},
				{
					"if": {"properties": {"role": {"const": "admin"}}},
					"then": {"required": ["level"]}
				}
			]
		}
	}`)
	genScalingRecords := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			_ = bw.WriteByte('[')
			for i := 0; i < n; i++ {
				if i > 0 {
					_ = bw.WriteByte(',')
				}
				if i%3 == 0 {
					_, _ = fmt.Fprintf(bw, `{"id":%d,"role":"admin","score":%d,"level":2}`, i, i%101)
				} else if i%3 == 1 {
					_, _ = fmt.Fprintf(bw, `{"id":%d,"role":"user","score":%d}`, i, i%101)
				} else {
					_, _ = fmt.Fprintf(bw, `{"id":%d,"role":"guest","score":%d}`, i, i%101)
				}
			}
			_, _ = bw.WriteString("]\n")
			return bw.Flush()
		}
	}

	return []TestCase{
		{
			Name:        "smoke_bool_true",
			Category:    CategorySmoke,
			Description: "Boolean schema true accepts any valid JSON value",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: []byte("true")}},
			Stdin:       []byte(`{"anything": [1, null]}`),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "smoke_bool_false",
			Category:    CategorySmoke,
			Description: "Boolean schema false rejects any instance with keyword 'false'",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: []byte("false")}},
			Stdin:       []byte(`42`),
			Oracle:      schemaReportOracle(false, []schemaErrorExpect{{InstanceLocation: "", KeywordLocPrefix: "#", Keywords: []string{"false"}}}),
		},
		{
			Name:        "smoke_basic_object_valid",
			Category:    CategorySmoke,
			Description: "Valid object satisfies type, required, properties, and minimum",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: basicObjSchema}},
			Stdin:       []byte(`{"name": "Ada", "age": 36}`),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "types_numeric_unicode_valid",
			Category:    CategoryConformance,
			Description: "1.0 matches integer, 0.3 matches multipleOf 0.1, '🚀a' has 2 Unicode scalars, const deep-equal",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: typesNumericUnicodeSchema}},
			Stdin:       []byte("{\"int_from_float\": 1.0, \"not_bool_num\": 3.5, \"step\": 0.3, \"emoji_str\": \"\U0001F680a\", \"fixed\": {\"b\": 2.0, \"a\": 1}, \"choice\": 10.0}"),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "types_numeric_unicode_invalid",
			Category:    CategoryConformance,
			Description: "true fails number, '🚀' fails minLength:2 (scalar count 1), 0.35 fails multipleOf 0.1",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: typesNumericUnicodeSchema}},
			Stdin:       []byte("{\"not_bool_num\": true, \"step\": 0.35, \"emoji_str\": \"\U0001F680\"}"),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "/emoji_str", KeywordLocPrefix: "#/properties/emoji_str/minLength", Keywords: []string{"minLength"}},
				{InstanceLocation: "/not_bool_num", KeywordLocPrefix: "#/properties/not_bool_num/type", Keywords: []string{"type"}},
				{InstanceLocation: "/step", KeywordLocPrefix: "#/properties/step/multipleOf", Keywords: []string{"multipleOf"}},
			}),
		},
		{
			Name:        "arrays_and_objects_invalid",
			Category:    CategoryConformance,
			Description: "prefixItems+items, uniqueItems deep-equal ([1,1.0] & reordered objects), contains min/max, additionalProperties:false, dependentRequired",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: arraysObjectsSchema}},
			Stdin:       []byte(`{"tuple": ["ok", 5, "not-bool"], "uniq": [{"a": 1, "b": 2}, {"b": 2.0, "a": 1}], "has": [15], "card": "4111", "extra": 99}`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "", KeywordLocPrefix: "#/dependentRequired", PrefixMatch: true, Keywords: []string{"dependentRequired"}},
				{InstanceLocation: "/extra", KeywordLocPrefix: "#/additionalProperties", Keywords: []string{"false", "additionalProperties"}},
				{InstanceLocation: "/has", KeywordLocPrefix: "#/properties/has/", PrefixMatch: true, Keywords: []string{"contains", "minContains"}},
				{InstanceLocation: "/tuple/2", KeywordLocPrefix: "#/properties/tuple/items/type", Keywords: []string{"type"}},
				{InstanceLocation: "/uniq", KeywordLocPrefix: "#/properties/uniq/uniqueItems", Keywords: []string{"uniqueItems"}},
			}),
		},
		{
			Name:        "combinators_and_ifthenelse_valid",
			Category:    CategoryConformance,
			Description: "if/else (without leaking if errors), anyOf, oneOf (exact 1 match), and not pass cleanly",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: combinatorsSchema}},
			Stdin:       []byte(`{"kind": "free", "free_tier": true, "any": 7, "one": 4, "ban": "allowed"}`),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "combinators_and_ifthenelse_invalid",
			Category:    CategoryConformance,
			Description: "if/then failure, anyOf 0 matches, oneOf 2 matches (6 divisible by 2 & 3), and not match",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: combinatorsSchema}},
			Stdin:       []byte(`{"kind": "pro", "any": false, "one": 6, "ban": "forbidden"}`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "", KeywordLocPrefix: "#/allOf/1/then/required", Keywords: []string{"required"}},
				{InstanceLocation: "/any", KeywordLocPrefix: "#/properties/any/anyOf", Keywords: []string{"anyOf"}},
				{InstanceLocation: "/ban", KeywordLocPrefix: "#/properties/ban/not", Keywords: []string{"not"}},
				{InstanceLocation: "/one", KeywordLocPrefix: "#/properties/one/oneOf", Keywords: []string{"oneOf"}},
			}),
		},
		{
			Name:        "recursive_ref_tree_valid",
			Category:    CategoryConformance,
			Description: "Productive recursive $ref linked list validates cleanly",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: recursiveNodeSchema}},
			Stdin:       []byte(`{"val": 1, "next": {"val": 2, "next": {"val": 3}}}`),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "recursive_ref_tree_leaf_err",
			Category:    CategoryConformance,
			Description: "Recursive $ref schema pinpoints deep leaf violation at /next/next/val",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: recursiveNodeSchema}},
			Stdin:       []byte(`{"val": 1, "next": {"val": 2, "next": {"val": -5}}}`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "/next/next/val", KeywordLocPrefix: "#/$defs/node/properties/val/minimum", Keywords: []string{"minimum"}},
			}),
		},
		{
			Name:        "full_multi_error_aggregation",
			Category:    CategoryConformance,
			Description: "Single object with 6 simultaneous violations collects and sorts ALL 6 errors",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: multiErrorSchema}},
			Stdin:       []byte(`{"c": 5, "d": "x", "arr": [1, "bad", false]}`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "", KeywordLocPrefix: "#/required", Keywords: []string{"required"}},
				{InstanceLocation: "", KeywordLocPrefix: "#/required", Keywords: []string{"required"}},
				{InstanceLocation: "/arr/1", KeywordLocPrefix: "#/properties/arr/items/type", Keywords: []string{"type"}},
				{InstanceLocation: "/arr/2", KeywordLocPrefix: "#/properties/arr/items/type", Keywords: []string{"type"}},
				{InstanceLocation: "/c", KeywordLocPrefix: "#/properties/c/minimum", Keywords: []string{"minimum"}},
				{InstanceLocation: "/d", KeywordLocPrefix: "#/properties/d/minLength", Keywords: []string{"minLength"}},
			}),
		},
		{
			Name:        "cyclic_ref_direct",
			Category:    CategoryAdversarial,
			Description: "Direct self-cycle {'$ref': '#'} terminates cleanly with $ref_cycle and exit 1",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: []byte(`{"$ref": "#"}`)}},
			Stdin:       []byte(`123`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "", KeywordLocPrefix: "#/$ref", Keywords: []string{"$ref_cycle"}},
			}),
		},
		{
			Name:        "cyclic_ref_mutual",
			Category:    CategoryAdversarial,
			Description: "Mutual cycle A <-> B at same instanceLocation terminates cleanly with $ref_cycle",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: mutualCycleSchema}},
			Stdin:       []byte(`"x"`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "", KeywordLocPrefix: "#/$defs/", PrefixMatch: true, Keywords: []string{"$ref_cycle"}},
			}),
		},
		{
			Name:        "dangling_ref_exits_2",
			Category:    CategoryAdversarial,
			Description: "Dangling local $ref '#/$defs/nope' fails as invalid schema with exit 2",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: []byte(`{"$ref": "#/$defs/nope"}`)}},
			Stdin:       []byte(`1`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "numeric_bounds_beyond_f64_invalid",
			Category:    CategoryAdversarial,
			Description: "Exact decimal bounds reject 9007199254740993 and 1e400 against maximum 9007199254740992 (and -9007199254740993 against minimum)",
			Argv:        []string{"--schema", "s.json"},
			Fixtures: []FixtureFile{{
				RelPath: "s.json",
				Content: []byte(`{
					"type": "object",
					"properties": {
						"a": {"maximum": 9007199254740992},
						"b": {"maximum": 9007199254740992},
						"c": {"minimum": -9007199254740992},
						"d": {"exclusiveMaximum": 9007199254740993}
					}
				}`),
			}},
			Stdin: []byte(`{"a": 9007199254740993, "b": 1e400, "c": -9007199254740993, "d": 9007199254740993}`),
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: "/a", KeywordLocPrefix: "#/properties/a/maximum", Keywords: []string{"maximum"}},
				{InstanceLocation: "/b", KeywordLocPrefix: "#/properties/b/maximum", Keywords: []string{"maximum"}},
				{InstanceLocation: "/c", KeywordLocPrefix: "#/properties/c/minimum", Keywords: []string{"minimum"}},
				{InstanceLocation: "/d", KeywordLocPrefix: "#/properties/d/exclusiveMaximum", Keywords: []string{"exclusiveMaximum"}},
			}),
		},
		{
			Name:        "numeric_bounds_beyond_f64_valid",
			Category:    CategoryAdversarial,
			Description: "Exact decimal bounds accept exact boundary values 9007199254740992 and -9007199254740992",
			Argv:        []string{"--schema", "s.json"},
			Fixtures: []FixtureFile{{
				RelPath: "s.json",
				Content: []byte(`{
					"type": "object",
					"properties": {
						"a": {"maximum": 9007199254740992},
						"c": {"minimum": -9007199254740992},
						"d": {"exclusiveMaximum": 9007199254740993}
					}
				}`),
			}},
			Stdin:  []byte(`{"a": 9007199254740992, "c": -9007199254740992, "d": 9007199254740992}`),
			Oracle: oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
		},
		{
			Name:        "stress_recursive_tree_1500",
			Category:    CategoryStress,
			Description: "1,500-deep recursive linked-list JSON validated against $defs/node pinpointing depth-1500 error",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: recursiveNodeSchema}},
			StdinGen:    genDeepTree,
			Oracle: schemaReportOracle(false, []schemaErrorExpect{
				{InstanceLocation: deepLeafLoc, KeywordLocPrefix: "#/$defs/node/properties/val/type", Keywords: []string{"type"}},
			}),
			Timeout: 15 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_scaling_20k_records",
			Category:    CategoryStress,
			Description: "Multi-keyword schema validation scaling from N=2,000 to 10N=20,000 objects",
			Argv:        []string{"--schema", "s.json"},
			Fixtures:    []FixtureFile{{RelPath: "s.json", Content: scalingSchema}},
			StdinGen:    genScalingRecords(20_000),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 96 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"--schema", "s.json"},
					SmallFixtures: []FixtureFile{{RelPath: "s.json", Content: scalingSchema}},
					SmallStdinGen: genScalingRecords(2_000),
					SmallOracle:   oracle.CanonicalJSON{ExpectedJSON: `{"valid": true, "errors": []}`, WantExit: 0},
					SmallTimeout:  30 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	}
}

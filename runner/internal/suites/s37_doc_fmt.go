package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite37DocFmt() ChallengeSuite {
	return ChallengeSuite{
		ID:              37,
		Slug:            "doc-fmt",
		Title:           "Wadler-Lindig Linear-Time Pretty-Printer & JSON/TOML Formatter",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-02", "DP-03"},
		Reuses:          []int{11, 12, 13, 18},
		Cases:           buildCases37DocFmt,
	}
}

// Minimal pure-Go reference Wadler-Lindig renderer (used solely by runner to generate exact expected stress digests).
type refDocKind int

const (
	refDocNil refDocKind = iota
	refDocText
	refDocLine
	refDocSoftLine
	refDocHardLine
	refDocNest
	refDocGroup
	refDocConcat
)

type refDoc struct {
	kind  refDocKind
	s     string
	n     int
	doc   *refDoc
	items []*refDoc
}

type refCmd struct {
	indent int
	flat   bool
	doc    *refDoc
}

func refVisualWidth(s string) int {
	w := 0
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if (r >= 0x1100 && r <= 0x115F) || (r >= 0x2E80 && r <= 0xA4CF) ||
			(r >= 0xAC00 && r <= 0xD7A3) || (r >= 0xF900 && r <= 0xFAFF) ||
			(r >= 0xFE10 && r <= 0xFE6F) || (r >= 0xFF00 && r <= 0xFF60) ||
			(r >= 0xFFE0 && r <= 0xFFE6) || (r >= 0x1F300 && r <= 0x1FAFF) ||
			(r >= 0x20000 && r <= 0x3FFFF) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func refPrettyFits(rem int, mainStack []refCmd, cursor int, first refCmd) bool {
	probe := []refCmd{first}
	for rem >= 0 {
		var cmd refCmd
		if len(probe) > 0 {
			cmd = probe[len(probe)-1]
			probe = probe[:len(probe)-1]
		} else if cursor >= 0 {
			cmd = mainStack[cursor]
			cursor--
		} else {
			return true
		}
		switch cmd.doc.kind {
		case refDocNil:
		case refDocText:
			rem -= refVisualWidth(cmd.doc.s)
		case refDocLine:
			if !cmd.flat {
				return true
			}
			rem--
		case refDocSoftLine:
			if !cmd.flat {
				return true
			}
		case refDocHardLine:
			if !cmd.flat {
				return true
			}
			return false
		case refDocNest:
			probe = append(probe, refCmd{indent: cmd.indent + cmd.doc.n, flat: cmd.flat, doc: cmd.doc.doc})
		case refDocGroup:
			probe = append(probe, refCmd{indent: cmd.indent, flat: true, doc: cmd.doc.doc})
		case refDocConcat:
			for j := len(cmd.doc.items) - 1; j >= 0; j-- {
				probe = append(probe, refCmd{indent: cmd.indent, flat: cmd.flat, doc: cmd.doc.items[j]})
			}
		}
	}
	return false
}

func refPrettyRender(root *refDoc, width int) string {
	var out strings.Builder
	col := 0
	stack := []refCmd{{indent: 0, flat: false, doc: root}}
	for len(stack) > 0 {
		cmd := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch cmd.doc.kind {
		case refDocNil:
		case refDocText:
			out.WriteString(cmd.doc.s)
			col += refVisualWidth(cmd.doc.s)
		case refDocLine:
			if cmd.flat {
				out.WriteByte(' ')
				col++
			} else {
				out.WriteByte('\n')
				for i := 0; i < cmd.indent; i++ {
					out.WriteByte(' ')
				}
				col = cmd.indent
			}
		case refDocSoftLine:
			if !cmd.flat {
				out.WriteByte('\n')
				for i := 0; i < cmd.indent; i++ {
					out.WriteByte(' ')
				}
				col = cmd.indent
			}
		case refDocHardLine:
			out.WriteByte('\n')
			for i := 0; i < cmd.indent; i++ {
				out.WriteByte(' ')
			}
			col = cmd.indent
		case refDocNest:
			stack = append(stack, refCmd{indent: cmd.indent + cmd.doc.n, flat: cmd.flat, doc: cmd.doc.doc})
		case refDocGroup:
			if cmd.flat {
				stack = append(stack, refCmd{indent: cmd.indent, flat: true, doc: cmd.doc.doc})
			} else {
				cand := refCmd{indent: cmd.indent, flat: true, doc: cmd.doc.doc}
				if refPrettyFits(width-col, stack, len(stack)-1, cand) {
					stack = append(stack, cand)
				} else {
					stack = append(stack, refCmd{indent: cmd.indent, flat: false, doc: cmd.doc.doc})
				}
			}
		case refDocConcat:
			for j := len(cmd.doc.items) - 1; j >= 0; j-- {
				stack = append(stack, refCmd{indent: cmd.indent, flat: cmd.flat, doc: cmd.doc.items[j]})
			}
		}
	}
	return out.String()
}

func buildNestedGroupStressIR(depth int) (jsonIR []byte, expectedRendered string) {
	// Builds depth-nested Group(Concat([Text("x"), Line, inner])) iteratively.
	cur := &refDoc{kind: refDocText, s: "END"}
	for i := 0; i < depth; i++ {
		cur = &refDoc{
			kind: refDocGroup,
			doc: &refDoc{
				kind: refDocConcat,
				items: []*refDoc{
					{kind: refDocText, s: "x"},
					{kind: refDocLine},
					cur,
				},
			},
		}
	}
	expectedRendered = refPrettyRender(cur, 40)

	var b bytes.Buffer
	for i := 0; i < depth; i++ {
		b.WriteString(`{"op":"group","doc":{"op":"concat","items":[{"op":"text","s":"x"},{"op":"line"},`)
	}
	b.WriteString(`{"op":"text","s":"END"}`)
	for i := 0; i < depth; i++ {
		b.WriteString(`]}}`)
	}
	return b.Bytes(), expectedRendered
}

func buildStressJSONDoc(records int) (rawJSON []byte, expectedFormatted string) {
	// Build a deterministic JSON array of `records` small objects (~5 nodes each:
	// records=100 -> 500 nodes, records=1000 -> 5,000 nodes), and compute its exact prettyx formatting at width=60, indent=2.
	var jBuf bytes.Buffer
	jBuf.WriteByte('[')
	elemDocs := make([]*refDoc, 0, records)
	for i := 0; i < records; i++ {
		if i > 0 {
			jBuf.WriteByte(',')
		}
		name := fmt.Sprintf("item_%04d", i)
		fmt.Fprintf(&jBuf, `{"tags":["t%d","ok"],"name":%q,"id":%d}`, i%7, name, i)

		// Lower using exact SPEC §3.2 rules (sorted keys: "id", "name", "tags")
		tagsDoc := &refDoc{
			kind: refDocGroup,
			doc: &refDoc{
				kind: refDocConcat,
				items: []*refDoc{
					{kind: refDocText, s: "["},
					{kind: refDocNest, n: 2, doc: &refDoc{
						kind: refDocConcat,
						items: []*refDoc{
							{kind: refDocSoftLine},
							{kind: refDocText, s: fmt.Sprintf(`"t%d"`, i%7)},
							{kind: refDocText, s: ","},
							{kind: refDocLine},
							{kind: refDocText, s: `"ok"`},
						},
					}},
					{kind: refDocSoftLine},
					{kind: refDocText, s: "]"},
				},
			},
		}
		objDoc := &refDoc{
			kind: refDocGroup,
			doc: &refDoc{
				kind: refDocConcat,
				items: []*refDoc{
					{kind: refDocText, s: "{"},
					{kind: refDocNest, n: 2, doc: &refDoc{
						kind: refDocConcat,
						items: []*refDoc{
							{kind: refDocSoftLine},
							{kind: refDocConcat, items: []*refDoc{{kind: refDocText, s: `"id"`}, {kind: refDocText, s: ": "}, {kind: refDocText, s: fmt.Sprintf("%d", i)}}},
							{kind: refDocText, s: ","},
							{kind: refDocLine},
							{kind: refDocConcat, items: []*refDoc{{kind: refDocText, s: `"name"`}, {kind: refDocText, s: ": "}, {kind: refDocText, s: fmt.Sprintf(`"%s"`, name)}}},
							{kind: refDocText, s: ","},
							{kind: refDocLine},
							{kind: refDocConcat, items: []*refDoc{{kind: refDocText, s: `"tags"`}, {kind: refDocText, s: ": "}, tagsDoc}},
						},
					}},
					{kind: refDocSoftLine},
					{kind: refDocText, s: "}"},
				},
			},
		}
		elemDocs = append(elemDocs, objDoc)
	}
	jBuf.WriteByte(']')

	joined := make([]*refDoc, 0, len(elemDocs)*3+1)
	joined = append(joined, &refDoc{kind: refDocSoftLine})
	for i, ed := range elemDocs {
		if i > 0 {
			joined = append(joined, &refDoc{kind: refDocText, s: ","}, &refDoc{kind: refDocLine})
		}
		joined = append(joined, ed)
	}
	root := &refDoc{
		kind: refDocGroup,
		doc: &refDoc{
			kind: refDocConcat,
			items: []*refDoc{
				{kind: refDocText, s: "["},
				{kind: refDocNest, n: 2, doc: &refDoc{kind: refDocConcat, items: joined}},
				{kind: refDocSoftLine},
				{kind: refDocText, s: "]"},
			},
		},
	}
	return jBuf.Bytes(), refPrettyRender(root, 60) + "\n"
}

func buildCases37DocFmt() []TestCase {
	// Smoke Doc IR: nested Group with Nest(2)
	// Flat (width=80): "let f = (a, b)" (14 chars) -> let's make it 28 chars: "fn call(alpha, beta, gamma)"
	smokeIR := []byte(`{
		"op": "group",
		"doc": {
			"op": "concat",
			"items": [
				{"op": "text", "s": "outer("},
				{"op": "nest", "n": 2, "doc": {
					"op": "concat",
					"items": [
						{"op": "softline"},
						{"op": "text", "s": "head,"},
						{"op": "line"},
						{"op": "group", "doc": {
							"op": "concat",
							"items": [
								{"op": "text", "s": "inner("},
								{"op": "nest", "n": 2, "doc": {
									"op": "concat",
									"items": [
										{"op": "softline"},
										{"op": "text", "s": "a,"},
										{"op": "line"},
										{"op": "text", "s": "b"}
									]
								}},
								{"op": "softline"},
								{"op": "text", "s": ")"}
							]
						}}
					]
				}},
				{"op": "softline"},
				{"op": "text", "s": ")"}
			]
		}
	}`)
	// width 80 -> "outer(head, inner(a, b))" (24 cols)
	// width 20 -> outer breaks, inner stays flat: "outer(\n  head,\n  inner(a, b)\n)" (max line 13 cols)
	// width 10 -> all break: "outer(\n  head,\n  inner(\n    a,\n    b\n  )\n)"
	wantW80 := "outer(head, inner(a, b))"
	wantW20 := "outer(\n  head,\n  inner(a, b)\n)"
	wantW10 := "outer(\n  head,\n  inner(\n    a,\n    b\n  )\n)"

	// Conformance 1: HardLine forces enclosing Group to break even at width 200; trailing text after Group participates in fits()!
	hardlineIR := []byte(`{
		"op": "group",
		"doc": {
			"op": "concat",
			"items": [
				{"op": "text", "s": "a"},
				{"op": "line"},
				{"op": "hardline"},
				{"op": "text", "s": "b"}
			]
		}
	}`)
	wantHardline := "a\n\nb"

	// Trailing text lookahead: Group("aa" Line "bb") followed by Text("cccc") on same line!
	// Flat total = 2 + 1 + 2 + 4 = 9 cols! At width 8, trailing "cccc" causes the Group to break!
	lookaheadIR := []byte(`{
		"op": "concat",
		"items": [
			{"op": "group", "doc": {
				"op": "concat",
				"items": [
					{"op": "text", "s": "aa"},
					{"op": "line"},
					{"op": "text", "s": "bb"}
				]
			}},
			{"op": "text", "s": "cccc"}
		]
	}`)
	wantLookaheadW9 := "aa bbcccc"
	wantLookaheadW8 := "aa\nbbcccc"

	// Conformance 2: Unicode CJK (width 6) + combining mark "e\u0301" (width 1):
	// Flat width = 6 + 1 + 3 = 10 cols (bytes=14, runes=8).
	unicodeIR := []byte("{\"op\":\"group\",\"doc\":{\"op\":\"concat\",\"items\":[{\"op\":\"text\",\"s\":\"日本語\"},{\"op\":\"line\"},{\"op\":\"text\",\"s\":\"e\u0301ab\"}]}}")
	wantUniW10 := "日本語 e\u0301ab"
	wantUniW9 := "日本語\ne\u0301ab"

	// Conformance 3: format-json exact (SPEC §3.2 worked example + width 40/80 + indent 4 + idempotence)
	jsonInput := []byte(`{"b":[1,2],"a":true}`)
	wantJSONW20 := "{\n  \"a\": true,\n  \"b\": [1, 2]\n}\n"
	wantJSONW80 := "{\"a\": true, \"b\": [1, 2]}\n"
	wantJSONW20I4 := "{\n    \"a\": true,\n    \"b\": [1, 2]\n}\n"

	// Conformance 4: format-toml exact (bare/quoted keys, nested subtable omitting empty intermediate, empty leaf, [[items]], wrapped array, inline table)
	tomlInput := strings.Join([]string{
		`z = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]`,
		`"a b" = "hi"`,
		`mix = [{ b = 2, a = 1 }, "x"]`,
		``,
		`[empty_leaf]`,
		``,
		`[parent.child]`,
		`k = true`,
		``,
		`[[items]]`,
		`name = "first"`,
		`[[items]]`,
		`name = "second"`,
	}, "\n") + "\n"
	wantTOMLW30 := strings.Join([]string{
		`"a b" = "hi"`,
		`mix = [{ a = 1, b = 2 }, "x"]`,
		`z = [`,
		`  1,`,
		`  2,`,
		`  3,`,
		`  4,`,
		`  5,`,
		`  6,`,
		`  7,`,
		`  8,`,
		`  9,`,
		`  10`,
		`]`,
		``,
		`[[items]]`,
		`name = "first"`,
		``,
		`[[items]]`,
		`name = "second"`,
		``,
		`[empty_leaf]`,
		``,
		`[parent.child]`,
		`k = true`,
	}, "\n") + "\n"

	// Gate 2 Stress A: 500-deep nested Groups
	nested500IR, nested500Want := buildNestedGroupStressIR(500)
	nested500SHA := sha256.Sum256([]byte(nested500Want))

	// Gate 2 Stress B: N=500 nodes (100 records) vs 10N=5,000 nodes (1,000 records) format-json
	smallJSON, smallJSONWant := buildStressJSONDoc(100)
	largeJSON, largeJSONWant := buildStressJSONDoc(1000)
	smallJSONSHA := sha256.Sum256([]byte(smallJSONWant))
	largeJSONSHA := sha256.Sum256([]byte(largeJSONWant))

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "doc_ir_group_width_transitions",
			Category:    CategorySmoke,
			Description: "Same Doc IR rendered at --width 80 (flat), --width 20 (outer break, inner flat), and --width 10 (all break)",
			Argv:        []string{"format-doc", "--width", "80"},
			Stdin:       smokeIR,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "DocIRWidthTransitions",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantW80)}).Verify(act); !res.Passed {
						res.Message = "width 80: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, tc := range []struct {
						w    string
						want string
					}{
						{"20", wantW20},
						{"10", wantW10},
					} {
						r, err := act.Invoke([]string{"format-doc", "--width", tc.w}, smokeIR)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(tc.want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("width %s: %s", tc.w, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "width 80/20/10 transitions verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "hardline_forces_group_break",
			Category:    CategoryConformance,
			Description: "HardLine forces enclosing Group to break even at --width 200; trailing text after Group participates in fits() lookahead",
			Argv:        []string{"format-doc", "--width", "200"},
			Stdin:       hardlineIR,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "HardLineAndLookahead",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantHardline)}).Verify(act); !res.Passed {
						res.Message = "hardline break: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r9, err := act.Invoke([]string{"format-doc", "--width", "9"}, lookaheadIR)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantLookaheadW9)}).Verify(r9); !res.Passed {
						res.Message = "lookahead width 9: " + res.Message
						return res
					}
					r8, err := act.Invoke([]string{"format-doc", "--width", "8"}, lookaheadIR)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantLookaheadW8)}).Verify(r8); !res.Passed {
						res.Message = "lookahead width 8: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "HardLine & trailing lookahead fits() verified"}
				},
			},
		},
		{
			Name:        "unicode_cjk_combining_width",
			Category:    CategoryConformance,
			Description: "CJK full-width (width 6) + combining mark (width 1) fits at --width 10 and breaks at --width 9 via #18 unicodex",
			Argv:        []string{"format-doc", "--width", "10"},
			Stdin:       unicodeIR,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "UnicodeVisualWidth",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantUniW10)}).Verify(act); !res.Passed {
						res.Message = "width 10 (must stay flat): " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r9, err := act.Invoke([]string{"format-doc", "--width", "9"}, unicodeIR)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantUniW9)}).Verify(r9); !res.Passed {
						res.Message = "width 9 (must break): " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "CJK & combining visual width boundary verified"}
				},
			},
		},
		{
			Name:        "format_json_exact_and_idempotent",
			Category:    CategoryConformance,
			Description: "format-json exact output at widths 20/80 & indents 2/4, strict idempotence, and CanonicalJSON preservation",
			Argv:        []string{"format-json", "--width", "20", "--indent", "2"},
			Stdin:       jsonInput,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FormatJSONIdempotent",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.AllOf{Oracles: []oracle.Oracle{
						oracle.ExactBytes{Expected: []byte(wantJSONW20)},
						oracle.CanonicalJSON{ExpectedJSON: string(jsonInput)},
					}}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Idempotence: format(format(x)) == format(x)
					idem, err := act.Invoke([]string{"format-json", "--width", "20", "--indent", "2"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantJSONW20)}).Verify(idem); !res.Passed {
						res.Message = "idempotence: " + res.Message
						return res
					}
					// Width 80 flat
					w80, err := act.Invoke([]string{"format-json", "--width", "80"}, jsonInput)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantJSONW80)}).Verify(w80); !res.Passed {
						res.Message = "width 80: " + res.Message
						return res
					}
					// Indent 4
					i4, err := act.Invoke([]string{"format-json", "--width", "20", "--indent", "4"}, jsonInput)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantJSONW20I4)}).Verify(i4); !res.Passed {
						res.Message = "indent 4: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "format-json exact & idempotent verified"}
				},
			},
		},
		{
			Name:        "format_toml_exact_and_idempotent",
			Category:    CategoryConformance,
			Description: "format-toml exact sorting, quoted keys, empty leaf, intermediate header elision, [[items]], wrapped array, inline table, and idempotence",
			Argv:        []string{"format-toml", "--width", "30", "--indent", "2"},
			Stdin:       []byte(tomlInput),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FormatTOMLIdempotent",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantTOMLW30)}).Verify(act); !res.Passed {
						res.Message = "format-toml: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Idempotence check
					idem, err := act.Invoke([]string{"format-toml", "--width", "30", "--indent", "2"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantTOMLW30)}).Verify(idem); !res.Passed {
						res.Message = "format-toml idempotence: " + res.Message
						return res
					}
					// Empty TOML -> empty stdout
					empty, err := act.Invoke([]string{"format-toml"}, []byte(""))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte{}}).Verify(empty)
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "invalid_ir_and_cli",
			Category:    CategoryAdversarial,
			Description: "Rejects unknown IR op, negative nest, newline inside text.s, invalid JSON/TOML (exit 1) and --width 0 / --indent -1 / bad subcmd (exit 2)",
			Argv:        []string{"format-doc", "--width", "80"},
			Stdin:       []byte(`{"op":"unknown"}`),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InvalidIRAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "unknown op: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad1 := []struct {
						label string
						argv  []string
						in    string
					}{
						{"neg_nest", []string{"format-doc"}, `{"op":"nest","n":-1,"doc":{"op":"nil"}}`},
						{"newline_in_text", []string{"format-doc"}, `{"op":"text","s":"a\nb"}`},
						{"bad_json", []string{"format-json"}, `{bad`},
						{"bad_toml", []string{"format-toml"}, `= missing_key`},
					}
					for _, tc := range bad1 {
						r, err := act.Invoke(tc.argv, []byte(tc.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					bad2 := [][]string{
						{"format-doc", "--width", "0"},
						{"format-json", "--indent", "-1"},
						{"format-json", "--indent", "17"},
						{"bogus"},
					}
					for _, argv := range bad2 {
						r, err := act.Invoke(argv, []byte("{}"))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 9 invalid IR/JSON/TOML/CLI checks rejected"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_nested_groups_anti_exp",
			Category:    CategoryStress,
			Description: "500-level deeply nested Group tree kills O(2^500) backtracking & stack overflow (exact SHA-256, PeakRSS <= M_base + 32 MiB, <= 5s)",
			Argv:        []string{"format-doc", "--width", "40"},
			Stdin:       nested500IR,
			Timeout:     5 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "NestedGroups500SHA",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 || len(act.Stdout) != len(nested500Want) || sha256.Sum256(act.Stdout) != nested500SHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("500-group render mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(nested500Want))}
					}
					return oracle.Result{Passed: true, Message: "500-level nested Groups rendered linearly & exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:        "stress_json_doc_scaling",
			Category:    CategoryStress,
			Description: "format-json --width 60 scaling over N=500 vs 10N=5,000 JSON nodes (exact SHA-256, PeakRSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"format-json", "--width", "60"},
			Stdin:       largeJSON,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FormatJSON5kSHA",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 || len(act.Stdout) != len(largeJSONWant) || sha256.Sum256(act.Stdout) != largeJSONSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("5k-node format-json mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(largeJSONWant))}
					}
					// Sanity-check valid JSON
					var chk any
					if err := json.Unmarshal(act.Stdout, &chk); err != nil {
						return oracle.Result{Passed: false, Message: "formatted output invalid JSON: " + err.Error()}
					}
					return oracle.Result{Passed: true, Message: "5k-node format-json exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"format-json", "--width", "60"},
					SmallStdin:   smallJSON,
					SmallTimeout: 15 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "FormatJSON500SHA",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 || len(act.Stdout) != len(smallJSONWant) || sha256.Sum256(act.Stdout) != smallJSONSHA {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("500-node format-json mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(smallJSONWant))}
							}
							return oracle.Result{Passed: true, Message: "500-node format-json exact"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	}
}

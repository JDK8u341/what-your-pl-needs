package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite34JSONPathEval() ChallengeSuite {
	return ChallengeSuite{
		ID:              34,
		Slug:            "jsonpath-eval",
		Title:           "RFC 9535 JSONPath Pratt Parser & Query Evaluator",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-03", "DP-04", "DP-14"},
		Reuses:          []int{2, 11, 12, 14, 19, 32},
		Cases:           buildCases34JSONPathEval,
	}
}

func writeStressJSONPathRecords(w io.Writer, n int) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	_ = bw.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		active := "false"
		if i%2 == 0 {
			active = "true"
		}
		vip := "false"
		if i%17 == 0 {
			vip = "true"
		}
		score := (i * 7) % 100
		name := fmt.Sprintf("u%d", i)
		if i%3 == 0 {
			name = fmt.Sprintf("user_%05d", i)
		}
		note := fmt.Sprintf("skip-%d", i)
		if i%5 == 0 {
			note = fmt.Sprintf("status ok-%d done", i)
		}
		_, _ = fmt.Fprintf(bw, `{"id":%d,"active":%s,"vip":%s,"score":%d,"name":%q,"note":%q}`, i, active, vip, score, name, note)
	}
	_, _ = bw.WriteString("]\n")
	return bw.Flush()
}

func expectedStressJSONPathIDs(n int) []int {
	var ids []int
	for i := 0; i < n; i++ {
		active := i%2 == 0
		vip := i%17 == 0
		score := (i * 7) % 100
		nameLen := len(fmt.Sprintf("u%d", i))
		if i%3 == 0 {
			nameLen = len(fmt.Sprintf("user_%05d", i))
		}
		hasOK := i%5 == 0
		// Filter: (@.active == true && @.score >= 50 || @.vip == true) && length(@.name) >= 5 && search(@.note, "ok-[0-9]+")
		if ((active && score >= 50) || vip) && nameLen >= 5 && hasOK {
			ids = append(ids, i)
		}
	}
	return ids
}

// verifyJSONPathIntArrayStream strictly verifies a JSON array of exact expected integers in exact order
// with zero extra elements and zero trailing tokens (while allowing valid JSON whitespace).
func verifyJSONPathIntArrayStream(wantIDs []int) func(r io.Reader) error {
	return func(r io.Reader) error {
		dec := json.NewDecoder(bufio.NewReaderSize(r, 64*1024))
		dec.UseNumber()
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("read array start: %w", err)
		}
		if d, ok := tok.(json.Delim); !ok || d != '[' {
			return fmt.Errorf("expected '[', got %v", tok)
		}
		for i, want := range wantIDs {
			if !dec.More() {
				return fmt.Errorf("JSON array truncated at index %d/%d", i, len(wantIDs))
			}
			t, err := dec.Token()
			if err != nil {
				return fmt.Errorf("read element[%d]: %w", i, err)
			}
			num, ok := t.(json.Number)
			if !ok {
				return fmt.Errorf("element[%d] = %T (%v), want JSON integer %d", i, t, t, want)
			}
			got, err := strconv.Atoi(string(num))
			if err != nil || got != want {
				return fmt.Errorf("element[%d] = %q, want %d", i, string(num), want)
			}
		}
		if dec.More() {
			return fmt.Errorf("JSON array has extra elements past expected %d", len(wantIDs))
		}
		endTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("read array end: %w", err)
		}
		if d, ok := endTok.(json.Delim); !ok || d != ']' {
			return fmt.Errorf("expected ']', got %v", endTok)
		}
		if extra, err := dec.Token(); err != io.EOF {
			if err != nil {
				return fmt.Errorf("trailing garbage after JSON array: %w", err)
			}
			return fmt.Errorf("unexpected trailing JSON token: %v", extra)
		}
		return nil
	}
}

func buildDeepJSONPathTree(depth int) ([]byte, string, string) {
	// Nested tree of depth 500 with target matches at depths 100, 250, 499 and a decoy at depth 300.
	var b bytes.Buffer
	for d := 0; d < depth; d++ {
		switch d {
		case 100:
			b.WriteString(`{"tag":"target","code":"AB-100","depth":100,"child":`)
		case 250:
			b.WriteString(`{"tag":"target","code":"XY-250","depth":250,"child":`)
		case 300:
			b.WriteString(`{"tag":"target","code":"bad-300","depth":300,"child":`)
		case 499:
			b.WriteString(`{"tag":"target","code":"ZZ-499","depth":499,"child":`)
		default:
			fmt.Fprintf(&b, `{"tag":"other","depth":%d,"child":`, d)
		}
	}
	b.WriteString("null")
	for d := 0; d < depth; d++ {
		b.WriteByte('}')
	}
	b.WriteByte('\n')

	var root map[string]any
	if err := json.Unmarshal(b.Bytes(), &root); err != nil {
		panic("invalid built-in deep JSONPath fixture")
	}
	var nodes []any
	var paths []string
	for d, node := 0, root; node != nil; d++ {
		switch d {
		case 100, 250, 499:
			nodes = append(nodes, node)
			paths = append(paths, "$"+strings.Repeat("['child']", d))
		}
		node, _ = node["child"].(map[string]any)
	}
	values, _ := json.Marshal(nodes)
	normalized, _ := json.Marshal(paths)
	return b.Bytes(), string(values), string(normalized)
}

func buildCases34JSONPathEval() []TestCase {
	storeDoc := []byte(`{
		"store": {
			"book": [
				{"category": "reference", "author": "Nigel Rees", "title": "Sayings of the Century", "price": 8.95},
				{"category": "fiction", "author": "Evelyn Waugh", "title": "Sword of Honour", "price": 12.99},
				{"category": "fiction", "author": "Herman Melville", "title": "Moby Dick", "isbn": "0-553-21311-3", "price": 8.99},
				{"category": "fiction", "author": "J. R. R. Tolkien", "title": "The Lord of the Rings", "isbn": "0-395-19395-8", "price": 22.99}
			],
			"bicycle": {
				"color": "red",
				"price": 399
			}
		}
	}`)

	sliceDoc := []byte(`["a","b","c","d","e","f","g"]`)

	funcDoc := []byte(`[
		{"id": 1, "s": "🚀", "arr": [1,2,3], "obj": {"a":1,"b":2}, "tags": ["x","y"], "code": "AB-12", "items": [99]},
		{"id": 2, "s": "ab", "arr": [1], "obj": {}, "tags": ["x"], "code": "xAB-12y", "items": [99, 100]},
		{"id": 3, "s": "c", "arr": [], "obj": {"k":1}, "tags": ["x","y","z"], "code": "ZZ-9", "items": []},
		{"id": 4, "n": 42, "code": "nope", "items": [42]}
	]`)

	// Note per RFC 9535 §2.3.5.2.2: existence test `@.c` is LogicalTrue whenever member "c" exists
	// (even if its value is JSON `false`, as on id=3!), and LogicalFalse only when absent (id=2, id=4).
	precNumDoc := []byte(`[
		{"id": 1, "a": 1, "b": 0, "c": true,  "n": 9007199254740992, "v": 1},
		{"id": 2, "a": 0, "b": 2,             "n": 9007199254740993, "v": "1"},
		{"id": 3, "a": 0, "b": 2, "c": false, "n": 1e400,            "v": "2"},
		{"id": 4, "a": 0, "b": 0,             "n": 1.0,              "v": 1e0}
	]`)

	escDoc := []byte(`{"a'b": 1, "c\\d": 2, "e\nf": 3, "中文": 4}`)

	deepTree, deepWantNodes, deepWantPaths := buildDeepJSONPathTree(500)
	stressFilterPath := `$[?(@.active == true && @.score >= 50 || @.vip == true) && length(@.name) >= 5 && search(@.note, "ok-[0-9]+")].id`
	smallIDs := expectedStressJSONPathIDs(2_000)
	largeIDs := expectedStressJSONPathIDs(20_000)

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "store_book_queries",
			Category:    CategorySmoke,
			Description: "Classic RFC 9535 bookstore queries (wildcard, descendant, multi-index, negative slice, filter) + --normalized-paths",
			Argv:        []string{"query", "--path", "$.store.book[*].author"},
			Stdin:       storeDoc,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "StoreBookQueries",
				Fn: func(act oracle.Actual) oracle.Result {
					wantAuthors := `["Nigel Rees","Evelyn Waugh","Herman Melville","J. R. R. Tolkien"]`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantAuthors}).Verify(act); !res.Passed {
						res.Message = "authors: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						// Deterministic RFC 8785 key order: "bicycle" < "book"
						{"descendant_price", []string{"query", "--path", "$..price"}, `[399,8.95,12.99,8.99,22.99]`},
						{"multi_index", []string{"query", "--path", "$..book[0,1].title"}, `["Sayings of the Century","Sword of Honour"]`},
						{"neg_slice", []string{"query", "--path", "$..book[-1:].title"}, `["The Lord of the Rings"]`},
						{"filter_lt10", []string{"query", "--path", "$..book[?@.price < 10].title"}, `["Sayings of the Century","Moby Dick"]`},
						{"norm_paths", []string{"query", "--normalized-paths", "--path", "$..book[?@.price < 10].title"}, `["$['store']['book'][0]['title']","$['store']['book'][2]['title']"]`},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, storeDoc)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 6 bookstore & normalized-path queries verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "slices_and_negative_step",
			Category:    CategoryConformance,
			Description: "RFC 9535 §2.3.4 slices: positive/negative start, end, step, reverse [::-1], and step==0 empty",
			Argv:        []string{"query", "--path", "$[1:5:2]"},
			Stdin:       sliceDoc,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "SlicesAndNegativeStep",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: `["b","d"]`}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						path, want string
					}{
						{"$[5:1:-2]", `["f","d"]`},
						{"$[::-1]", `["g","f","e","d","c","b","a"]`},
						{"$[0:5:0]", `[]`},
						{"$[-3:]", `["e","f","g"]`},
						{"$[-1:-4:-1]", `["g","f","e"]`},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"query", "--path", c.path}, sliceDoc)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("path=%s: %s", c.path, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 6 slice edge cases verified"}
				},
			},
		},
		{
			Name:        "all_5_functions_regex",
			Category:    CategoryConformance,
			Description: "RFC 9535 length() (UTF-8 scalar emoji=1), count(), match() vs search() (#32 regexx), value(), invalid runtime regex -> false, Nothing == Nothing",
			Argv:        []string{"query", "--path", `$[?length(@.s) == 1].id`},
			Stdin:       funcDoc,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "All5FunctionsRegex",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: `[1,3]`}).Verify(act); !res.Passed {
						res.Message = "length emoji: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label, path, want string
					}{
						{"length_arr_obj", `$[?length(@.arr) == 3 && length(@.obj) == 2].id`, `[1]`},
						{"count_nodes", `$[?count(@.tags[*]) >= 2].id`, `[1,3]`},
						{"match_full", `$[?match(@.code, "[A-Z]{2}-[0-9]+")].id`, `[1,3]`},
						{"search_substr", `$[?search(@.code, "[A-Z]{2}-[0-9]+")].id`, `[1,2,3]`},
						{"bad_runtime_regex_false", `$[?match(@.code, "[z-a]")].id`, `[]`},
						{"value_singleton", `$[?value(@.items[*]) == 99].id`, `[1]`},
						{"nothing_eq_nothing", `$[?@.missing1 == @.missing2].id`, `[1,2,3,4]`},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"query", "--path", c.path}, funcDoc)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 5 RFC 9535 standard functions verified"}
				},
			},
		},
		{
			Name:        "pratt_prec_and_exact_num",
			Category:    CategoryConformance,
			Description: "Pratt operator precedence (|| < && < !), parentheses, exact decimal comparison beyond float64 (2^53 & 1e400), and cross-type < returning false",
			Argv:        []string{"query", "--path", `$[?@.a == 1 || @.b == 2 && !@.c].id`},
			Stdin:       precNumDoc,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "PrattPrecAndExactNum",
				Fn: func(act oracle.Actual) oracle.Result {
					// id=1 matches (@.a==1); id=2 matches (@.b==2 && !@.c); id=3 fails (!@.c)
					if res := (oracle.CanonicalJSON{ExpectedJSON: `[1,2]`}).Verify(act); !res.Passed {
						res.Message = "prec a || b && !c: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label, path, want string
					}{
						{"parens_override", `$[?(@.a == 1 || @.b == 2) && !@.c].id`, `[2]`},
						{"exact_2pow53_lt", `$[?@.n < 9007199254740993].id`, `[1,4]`},
						{"exact_2pow53_eq", `$[?@.n == 9007199254740992].id`, `[1]`},
						{"exact_1e400_gt", `$[?@.n > 9007199254740993].id`, `[3]`},
						{"exact_1_eq_1p0", `$[?@.v == 1].id`, `[1,4]`},
						{"cross_type_lt_false", `$[?@.v < "2"].id`, `[2]`},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"query", "--path", c.path}, precNumDoc)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "Pratt precedence & exact decimal comparisons verified"}
				},
			},
		},
		{
			Name:        "normalized_path_escaping",
			Category:    CategoryConformance,
			Description: "RFC 9535 §2.7 Normalized Path single-quote escaping for ', \\, \\n, and UTF-8 keys in RFC 8785 key order",
			Argv:        []string{"query", "--normalized-paths", "--path", "$.*"},
			Stdin:       escDoc,
			Timeout:     10 * time.Second,
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: `["$['a\\'b']","$['c\\\\d']","$['e\\nf']","$['中文']"]`},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "static_type_rejections",
			Category:    CategoryAdversarial,
			Description: "Rejects RFC 9535 static type errors, non-singular comparisons, -0/01 indices, syntax errors (exit 1 w/ stderr diag) and CLI errors (exit 2)",
			Argv:        []string{"query", "--path", "$[?true]"},
			Stdin:       []byte(`[1,2]`),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "StaticTypeRejections",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2, RequireEmptyStdout: true}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "$[?true]: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					badPaths := []string{
						`$[?1]`,
						`$[?!false]`,
						`$[?@.a[*] == 1]`,
						`$[?length(@.a)]`,
						`$[?match(@.a, "x") == true]`,
						`$[?length(@.a, @.b) == 1]`,
						`$[-0]`,
						`$[01]`,
						`$.`,
						`no_dollar.a`,
					}
					for _, p := range badPaths {
						r, err := act.Invoke([]string{"query", "--path", p}, []byte(`[{"a":[1]}]`))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("path=%q: %s", p, res.Message)
							return res
						}
					}
					for _, argv := range [][]string{{"query"}, {"bogus"}} {
						r, err := act.Invoke(argv, []byte(`{}`))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 13 static type, syntax, and CLI rejections passed"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_deep_descendant_500",
			Category:    CategoryStress,
			Description: "500-deep nested JSON tree queried with descendant filter + match() regex (values & --normalized-paths, PeakRSS <= M_base + 48 MiB, < 15s)",
			Argv:        []string{"query", "--path", `$..[?@.tag == "target" && match(@.code, "^[A-Z]{2}-[0-9]+$")]`},
			Stdin:       deepTree,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "DeepDescendant500",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: deepWantNodes}).Verify(act); !res.Passed {
						res.Message = "values: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r, err := act.Invoke([]string{"query", "--normalized-paths", "--path", `$..[?@.tag == "target" && match(@.code, "^[A-Z]{2}-[0-9]+$")]`}, deepTree)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.CanonicalJSON{ExpectedJSON: deepWantPaths}).Verify(r)
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
			},
		},
		{
			Name:           "stress_scaling_20k",
			Category:       CategoryStress,
			Description:    "Array of N=2,000 vs 10N=20,000 objects filtered via Pratt &&/||/comparisons/length()/search() (exact IDs, RSS <= M_base + 96 MiB, ratio <= 25)",
			Argv:           []string{"query", "--path", stressFilterPath},
			StdinGen:       func(w io.Writer) error { return writeStressJSONPathRecords(w, 20_000) },
			StdoutConsumer: verifyJSONPathIntArrayStream(largeIDs),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 96 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"query", "--path", stressFilterPath},
					SmallStdinGen:       func(w io.Writer) error { return writeStressJSONPathRecords(w, 2_000) },
					SmallStdoutConsumer: verifyJSONPathIntArrayStream(smallIDs),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}

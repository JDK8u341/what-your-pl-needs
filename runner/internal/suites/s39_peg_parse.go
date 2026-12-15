package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite39PEGParse() ChallengeSuite {
	return ChallengeSuite{
		ID:              39,
		Slug:            "peg-parse",
		Title:           "PEG Grammar Compiler, Left-Recursion Validator & Packrat Parser",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03", "DP-04"},
		Reuses:          []int{2, 5, 6, 11, 12, 19, 38},
		Cases:           buildCases39PEGParse,
	}
}

type pegASTNode struct {
	Rule     string       `json:"rule"`
	Start    int          `json:"start"`
	End      int          `json:"end"`
	Text     string       `json:"text"`
	Children []pegASTNode `json:"children"`
}

func buildNestedPackratAST(depth int) (input string, wantJSON string) {
	input = strings.Repeat("(", depth) + "1" + strings.Repeat(")", depth)
	var build func(d int) pegASTNode
	build = func(d int) pegASTNode {
		start := d
		end := len(input) - d
		if d == depth {
			return pegASTNode{Rule: "Expr", Start: start, End: end, Text: "1", Children: []pegASTNode{}}
		}
		return pegASTNode{
			Rule:     "Expr",
			Start:    start,
			End:      end,
			Text:     input[start:end],
			Children: []pegASTNode{build(d + 1)},
		}
	}
	b, _ := json.Marshal(build(0))
	return input, string(b)
}

func buildPEGListInput(n int) (input []byte, itemTexts []string, itemStarts []int, itemEnds []int) {
	var b bytes.Buffer
	b.WriteByte('[')
	itemTexts = make([]string, n)
	itemStarts = make([]int, n)
	itemEnds = make([]int, n)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		itemStarts[i] = b.Len()
		tok := "k=" + strconv.Itoa(i)
		b.WriteString(tok)
		itemEnds[i] = b.Len()
		itemTexts[i] = tok
	}
	b.WriteByte(']')
	return b.Bytes(), itemTexts, itemStarts, itemEnds
}

func verifyPEGListAST(raw []byte, fullInput []byte, itemTexts []string, itemStarts, itemEnds []int) error {
	var root pegASTNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return fmt.Errorf("invalid AST JSON: %w", err)
	}
	if root.Rule != "List" || root.Start != 0 || root.End != len(fullInput) || root.Text != string(fullInput) {
		return fmt.Errorf("root mismatch: rule=%q [%d..%d] len(text)=%d want=%d", root.Rule, root.Start, root.End, len(root.Text), len(fullInput))
	}
	if len(root.Children) != len(itemTexts) {
		return fmt.Errorf("root children count = %d, want %d", len(root.Children), len(itemTexts))
	}
	for i, ch := range root.Children {
		if ch.Rule != "Item" || ch.Start != itemStarts[i] || ch.End != itemEnds[i] || ch.Text != itemTexts[i] || len(ch.Children) != 0 {
			return fmt.Errorf("child[%d] = (%q,[%d..%d],%q,ch=%d), want (Item,[%d..%d],%q,0)",
				i, ch.Rule, ch.Start, ch.End, ch.Text, len(ch.Children), itemStarts[i], itemEnds[i], itemTexts[i])
		}
	}
	return nil
}

func buildCases39PEGParse() []TestCase {
	// Smoke grammar: Arithmetic with precedence & comments
	arithGrammar := strings.Join([]string{
		`# Arithmetic PEG grammar`,
		`Expr   <- WS Term (WS ('+' / '-') WS Term)* WS`,
		`Term   <- Factor (WS ('*' / '/') WS Factor)*`,
		`Factor <- '(' WS Expr WS ')' / Num`,
		`Num    <- [0-9]+`,
		`WS     <- [ \t]*`,
	}, "\n") + "\n"

	// Conformance 1: Ordered choice, & / ! lookahead (0 AST children, 0 bytes), UTF-8 scalar . / [α-ω], zero-width ('a'?)*
	featGrammar := strings.Join([]string{
		`Doc    <- Kw / Ident`,
		`Kw     <- "if" ![A-Za-z0-9_]`,
		`Ident  <- [A-Za-z_][A-Za-z0-9_]*`,
		`Pred   <- &'a' . 'b'`,
		`Greek  <- [α-ω]+`,
		`ZeroW  <- ('a'?)* 'z'`,
	}, "\n") + "\n"

	// Conformance 2: Left recursion grammars (direct, indirect 3-cycle, nullable-prefix indirect!)
	lrDirect := "E <- E '+' '1' / '1'\n"
	lrIndirect := "A <- B / 'x'\nB <- C\nC <- A\n"
	lrNullable := "A <- Opt B\nOpt <- 'a'?\nB <- A / 'b'\n"

	// Conformance 3: Farthest failure & !e suppression
	ffGrammar := strings.Join([]string{
		`Expr <- Num ('+' Num)*`,
		`Num  <- [0-9]+`,
		`Safe <- !'!' [0-9]+`,
	}, "\n") + "\n"

	// Gate 2 Stress A: Depth-30 Packrat anti-exponential killer (61 bytes -> O(2^30) without memo!)
	packratGrammar := "Expr <- '(' Expr ')' '+' Expr / '(' Expr ')' / '1'\n"
	packratIn, packratWantJSON := buildNestedPackratAST(30)

	// Gate 2 Stress B: Flat list grammar scaling N=500 vs 10N=5,000 items
	listGrammar := "List <- '[' Item (',' Item)* ']'\nItem <- [a-z]+ '=' [0-9]+\n"
	smallListIn, smallTexts, smallStarts, smallEnds := buildPEGListInput(500)
	largeListIn, largeTexts, largeStarts, largeEnds := buildPEGListInput(5_000)

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "arith_and_json_peg_parse",
			Category:    CategorySmoke,
			Description: "Arithmetic PEG grammar check metadata (incl. nullable WS) and exact AST JSON on '1 + 2 * 3'",
			Argv:        []string{"check", "--grammar", "arith.peg"},
			Fixtures:    []FixtureFile{{RelPath: "arith.peg", Content: []byte(arithGrammar)}},
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "ArithPEGCheckAndParse",
				Fn: func(act oracle.Actual) oracle.Result {
					wantCheck := `{"valid":true,"start":"Expr","rules":["Expr","Factor","Num","Term","WS"],"nullable":["WS"]}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantCheck}).Verify(act); !res.Passed {
						res.Message = "check: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Parse "1+2*3" (no spaces so WS nodes are empty-text children)
					r, err := act.Invoke([]string{"parse", "--grammar", "arith.peg"}, []byte("1+2*3"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantAST := `{
						"rule":"Expr","start":0,"end":5,"text":"1+2*3","children":[
							{"rule":"WS","start":0,"end":0,"text":"","children":[]},
							{"rule":"Term","start":0,"end":1,"text":"1","children":[
								{"rule":"Factor","start":0,"end":1,"text":"1","children":[
									{"rule":"Num","start":0,"end":1,"text":"1","children":[]}
								]}
							]},
							{"rule":"WS","start":1,"end":1,"text":"","children":[]},
							{"rule":"WS","start":2,"end":2,"text":"","children":[]},
							{"rule":"Term","start":2,"end":5,"text":"2*3","children":[
								{"rule":"Factor","start":2,"end":3,"text":"2","children":[
									{"rule":"Num","start":2,"end":3,"text":"2","children":[]}
								]},
								{"rule":"WS","start":3,"end":3,"text":"","children":[]},
								{"rule":"WS","start":4,"end":4,"text":"","children":[]},
								{"rule":"Factor","start":4,"end":5,"text":"3","children":[
									{"rule":"Num","start":4,"end":5,"text":"3","children":[]}
								]}
							]},
							{"rule":"WS","start":5,"end":5,"text":"","children":[]}
						]
					}`
					return (oracle.CanonicalJSON{ExpectedJSON: wantAST}).Verify(r)
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "ordered_choice_predicates_and_utf8",
			Category:    CategoryConformance,
			Description: "Ordered choice (Kw vs Ident), &/! predicates (0 AST children, 0 bytes), Unicode [α-ω], zero-width ('a'?)* guard, and --prefix vs full consumption",
			Argv:        []string{"parse", "--grammar", "feat.peg"},
			Fixtures:    []FixtureFile{{RelPath: "feat.peg", Content: []byte(featGrammar)}},
			Stdin:       []byte("ifx"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "OrderedChoicePredicatesUTF8",
				Fn: func(act oracle.Actual) oracle.Result {
					// "ifx": Kw fails on !ident-char, falls through to Ident!
					wantIfx := `{"rule":"Doc","start":0,"end":3,"text":"ifx","children":[{"rule":"Ident","start":0,"end":3,"text":"ifx","children":[]}]}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantIfx}).Verify(act); !res.Passed {
						res.Message = "ifx -> Ident: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						in    string
						want  string
					}{
						{"kw_if", []string{"parse", "--grammar", "feat.peg"}, "if", `{"rule":"Doc","start":0,"end":2,"text":"if","children":[{"rule":"Kw","start":0,"end":2,"text":"if","children":[]}]}`},
						{"and_pred_zero_children", []string{"parse", "--grammar", "feat.peg", "--start", "Pred"}, "ab", `{"rule":"Pred","start":0,"end":2,"text":"ab","children":[]}`},
						{"utf8_greek", []string{"parse", "--grammar", "feat.peg", "--start", "Greek"}, "αβγ", `{"rule":"Greek","start":0,"end":6,"text":"αβγ","children":[]}`},
						{"zero_width_star_guard", []string{"parse", "--grammar", "feat.peg", "--start", "ZeroW"}, "aaz", `{"rule":"ZeroW","start":0,"end":3,"text":"aaz","children":[]}`},
						{"prefix_mode", []string{"parse", "--grammar", "feat.peg", "--start", "Ident", "--prefix"}, "foo 123", `{"rule":"Ident","start":0,"end":3,"text":"foo","children":[]}`},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, []byte(c.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					// Without --prefix, trailing " 123" MUST fail with exit 1 & empty stdout!
					rTrail, err := act.Invoke([]string{"parse", "--grammar", "feat.peg", "--start", "Ident"}, []byte("foo 123"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}).Verify(rTrail)
				},
			},
		},
		{
			Name:        "static_left_recursion_reject",
			Category:    CategoryConformance,
			Description: "Statically rejects direct, indirect 3-cycle, and nullable-prefix indirect left recursion in BOTH check and parse (exit 1)",
			Argv:        []string{"check", "--grammar", "direct.peg"},
			Fixtures: []FixtureFile{
				{RelPath: "direct.peg", Content: []byte(lrDirect)},
				{RelPath: "indirect.peg", Content: []byte(lrIndirect)},
				{RelPath: "nullable.peg", Content: []byte(lrNullable)},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "StaticLeftRecursionReject",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "check direct LR: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, gf := range []string{"direct.peg", "indirect.peg", "nullable.peg"} {
						for _, sub := range []string{"check", "parse"} {
							r, err := act.Invoke([]string{sub, "--grammar", gf}, []byte("1"))
							if err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							if res := reject1.Verify(r); !res.Passed {
								res.Message = fmt.Sprintf("%s %s: %s", sub, gf, res.Message)
								return res
							}
						}
					}
					return oracle.Result{Passed: true, Message: "direct, indirect, and nullable-prefix left recursion rejected statically"}
				},
			},
		},
		{
			Name:        "farthest_failure_and_diagx",
			Category:    CategoryConformance,
			Description: "Farthest-failure JSON & #19 diagx text diagnostics on stderr (0B stdout) with !e suppression verified",
			Argv:        []string{"parse", "--grammar", "ff.peg", "--diag-format", "json"},
			Fixtures:    []FixtureFile{{RelPath: "ff.peg", Content: []byte(ffGrammar)}},
			Stdin:       []byte("1+2x"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FarthestFailureAndDiagx",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}).Verify(act); !res.Passed {
						res.Message = "json diag exit/stdout: " + res.Message
						return res
					}
					var errObj struct {
						Error    string   `json:"error"`
						Offset   int      `json:"offset"`
						Line     int      `json:"line"`
						Col      int      `json:"col"`
						Expected []string `json:"expected"`
					}
					if err := json.Unmarshal(act.Stderr, &errObj); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("stderr not valid JSON diag: %v (%q)", err, string(act.Stderr))}
					}
					if errObj.Error != "parse_error" || errObj.Offset != 3 || errObj.Line != 1 || errObj.Col != 4 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("unexpected diag location: %+v", errObj)}
					}
					hasPlus, hasEOF := false, false
					for _, e := range errObj.Expected {
						if strings.Contains(e, "+") {
							hasPlus = true
						}
						if e == "EOF" {
							hasEOF = true
						}
					}
					if !hasPlus || !hasEOF {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("expected '+' and 'EOF' in %v", errObj.Expected)}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// --diag-format text renders #19 diagx on stderr with 0B stdout
					rTxt, err := act.Invoke([]string{"parse", "--grammar", "ff.peg", "--diag-format", "text"}, []byte("1+2x"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}).Verify(rTxt); !res.Passed {
						res.Message = "text diag: " + res.Message
						return res
					}
					// Negative lookahead !'!' failure MUST NOT leak '!' into expected!
					rNot, err := act.Invoke([]string{"parse", "--grammar", "ff.peg", "--start", "Safe", "--diag-format", "json"}, []byte("!1"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}).Verify(rNot); !res.Passed {
						res.Message = "!e fail: " + res.Message
						return res
					}
					var notObj struct {
						Expected []string `json:"expected"`
					}
					if err := json.Unmarshal(rNot.Stderr, &notObj); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("!e stderr JSON: %v", err)}
					}
					for _, e := range notObj.Expected {
						if strings.Contains(e, "!") {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("!e lookahead leaked into expected: %v", notObj.Expected)}
						}
					}
					return oracle.Result{Passed: true, Message: "farthest-failure JSON, diagx text, and !e suppression verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "bad_grammar_and_cli",
			Category:    CategoryAdversarial,
			Description: "Rejects empty/duplicate/undefined/bad-class grammars, unknown --start, invalid UTF-8 (exit 1) and bad CLI (exit 2)",
			Argv:        []string{"check", "--grammar", "empty.peg"},
			Fixtures: []FixtureFile{
				{RelPath: "empty.peg", Content: []byte("# only comment\n")},
				{RelPath: "dup.peg", Content: []byte("A <- 'a'\nA <- 'b'\n")},
				{RelPath: "undef.peg", Content: []byte("A <- Missing\n")},
				{RelPath: "badclass.peg", Content: []byte("A <- [z-a]\n")},
				{RelPath: "ok.peg", Content: []byte("A <- .\n")},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BadGrammarAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "empty grammar: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad1 := []struct {
						label string
						argv  []string
						in    []byte
					}{
						{"dup_rule", []string{"check", "--grammar", "dup.peg"}, nil},
						{"undef_rule", []string{"check", "--grammar", "undef.peg"}, nil},
						{"bad_class", []string{"check", "--grammar", "badclass.peg"}, nil},
						{"unknown_start", []string{"parse", "--grammar", "ok.peg", "--start", "Nope"}, []byte("a")},
						{"invalid_utf8", []string{"parse", "--grammar", "ok.peg"}, []byte{0xFF, 0xFE}},
					}
					for _, tc := range bad1 {
						r, err := act.Invoke(tc.argv, tc.in)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					for _, argv := range [][]string{
						{"parse", "--grammar", "ok.peg", "--diag-format", "xml"},
						{"check"},
						{"bogus"},
					} {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 9 grammar & CLI error checks passed"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_packrat_anti_exponential",
			Category:    CategoryStress,
			Description: "61-byte depth-30 backtracking PEG grammar kills non-memoized O(2^30) descent (exact AST JSON, PeakRSS <= M_base + 32 MiB, <= 5s)",
			Argv:        []string{"parse", "--grammar", "packrat.peg"},
			Fixtures:    []FixtureFile{{RelPath: "packrat.peg", Content: []byte(packratGrammar)}},
			Stdin:       []byte(packratIn),
			Timeout:     5 * time.Second,
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: packratWantJSON},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:        "stress_peg_linear_scaling",
			Category:    CategoryStress,
			Description: "Packrat PEG list grammar scaling over N=500 vs 10N=5,000 items (exact AST verification, PeakRSS <= M_base + 48 MiB, ratio <= 25)",
			Argv:        []string{"parse", "--grammar", "list.peg"},
			Fixtures:    []FixtureFile{{RelPath: "list.peg", Content: []byte(listGrammar)}},
			Stdin:       largeListIn,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "PEGList5000AST",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if err := verifyPEGListAST(act.Stdout, largeListIn, largeTexts, largeStarts, largeEnds); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return oracle.Result{Passed: true, Message: "5,000-item PEG AST exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"parse", "--grammar", "list.peg"},
					SmallFixtures: []FixtureFile{{RelPath: "list.peg", Content: []byte(listGrammar)}},
					SmallStdin:    smallListIn,
					SmallTimeout:  15 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "PEGList500AST",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d", act.ExitCode)}
							}
							if err := verifyPEGListAST(act.Stdout, smallListIn, smallTexts, smallStarts, smallEnds); err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							return oracle.Result{Passed: true, Message: "500-item PEG AST exact"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	}
}

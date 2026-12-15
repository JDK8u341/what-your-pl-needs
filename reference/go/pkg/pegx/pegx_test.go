package pegx

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestArithAndJSONPEGParse(t *testing.T) {
	// 1. Spec canonical example: Expr <- Num (('+' / '*') Num)*; Num <- [0-9]+
	g, err := CompileGrammar(`
# Arithmetic example
Expr <- Num (('+' / '*') Num)*;
Num  <- [0-9]+
`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	if g.StartRule != "Expr" || !reflect.DeepEqual(g.SortedNames, []string{"Expr", "Num"}) || len(g.NullableNames) != 0 {
		t.Fatalf("unexpected grammar metadata: start=%q rules=%v nullable=%v", g.StartRule, g.SortedNames, g.NullableNames)
	}

	ast, err := Parse(g, "", []byte("1+2*3"), false)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	gotBytes, err := jsonx.EncodeCompact(ast.ToJSON())
	if err != nil {
		t.Fatalf("EncodeCompact failed: %v", err)
	}
	wantJSON := `{"children":[{"children":[],"end":1,"rule":"Num","start":0,"text":"1"},{"children":[],"end":3,"rule":"Num","start":2,"text":"2"},{"children":[],"end":5,"rule":"Num","start":4,"text":"3"}],"end":5,"rule":"Expr","start":0,"text":"1+2*3"}`
	if string(gotBytes) != wantJSON {
		t.Fatalf("AST JSON mismatch:\n got: %s\nwant: %s", string(gotBytes), wantJSON)
	}

	// 2. Full arithmetic precedence grammar with whitespace
	arithGram := `
Expr   <- WS Term (WS ('+' / '-') WS Term)* WS
Term   <- Factor (WS ('*' / '/') WS Factor)*
Factor <- '(' WS Expr WS ')' / Num
Num    <- [0-9]+
WS     <- [ \t\r\n]*
`
	ag, err := CompileGrammar(arithGram)
	if err != nil {
		t.Fatalf("CompileGrammar(arith) failed: %v", err)
	}
	if !reflect.DeepEqual(ag.NullableNames, []string{"WS"}) {
		t.Fatalf("arith nullable: got %v, want [WS]", ag.NullableNames)
	}
	aAST, err := Parse(ag, "", []byte(" (10 + 20) * 3 "), false)
	if err != nil {
		t.Fatalf("Parse(arith) failed: %v", err)
	}
	if aAST.Rule != "Expr" || aAST.Start != 0 || aAST.End != 15 {
		t.Fatalf("arith root mismatch: %+v", aAST)
	}

	// 3. Mini-JSON PEG grammar
	jsonGram := `
JSON   <- WS Value WS
Value  <- Object / Array / String / Number / Bool / Null
Object <- '{' WS (Pair (WS ',' WS Pair)*)? WS '}'
Pair   <- String WS ':' WS Value
Array  <- '[' WS (Value (WS ',' WS Value)*)? WS ']'
String <- '"' ('\\' ["\\/bfnrt] / !["\\] .)* '"'
Number <- '-'? ('0' / [1-9][0-9]*) ('.' [0-9]+)?
Bool   <- "true" / "false"
Null   <- "null"
WS     <- [ \t\r\n]*
`
	jg, err := CompileGrammar(jsonGram)
	if err != nil {
		t.Fatalf("CompileGrammar(json) failed: %v", err)
	}
	jIn := []byte(`{"k": [1, -2.5, true, false, null, "hi\"there"]}`)
	jAST, err := Parse(jg, "", jIn, false)
	if err != nil {
		t.Fatalf("Parse(json) failed: %v", err)
	}
	if jAST.Rule != "JSON" || jAST.End != len(jIn) {
		t.Fatalf("json root mismatch: end=%d want %d", jAST.End, len(jIn))
	}
}

func TestOrderedChoicePredicatesUTF8AndZeroWidth(t *testing.T) {
	// 1. Ordered choice: first match wins ('a' before 'ab')
	gChoice, err := CompileGrammar(`S <- 'a' / 'ab'`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	// Without --prefix: 'a' wins at 0..1, fails full consumption at offset 1 expecting EOF!
	if _, err := Parse(gChoice, "", []byte("ab"), false); err == nil {
		t.Fatal("ordered choice 'a'/'ab' on 'ab' should fail full-input parse")
	} else if pe, ok := err.(*ParseError); !ok || pe.Offset != 1 || !reflect.DeepEqual(pe.Expected, []string{"EOF"}) {
		t.Fatalf("unexpected error: %+v", err)
	}
	// With --prefix: succeeds matching "a"
	astPref, err := Parse(gChoice, "", []byte("ab"), true)
	if err != nil || astPref.End != 1 || astPref.Text != "a" {
		t.Fatalf("prefix parse mismatch: ast=%+v err=%v", astPref, err)
	}

	// 2. &e and !e emit ZERO AST children and consume ZERO bytes!
	gPred, err := CompileGrammar(`
Main <- &Ident !Keyword Ident
Keyword <- "if" ![a-zA-Z0-9_]
Ident <- [a-zA-Z_][a-zA-Z0-9_]*
`)
	if err != nil {
		t.Fatalf("CompileGrammar(pred) failed: %v", err)
	}
	// "iffy" starts with "if" but not Keyword -> matches Ident once!
	astPred, err := Parse(gPred, "", []byte("iffy"), false)
	if err != nil {
		t.Fatalf("Parse(iffy) failed: %v", err)
	}
	if len(astPred.Children) != 1 || astPred.Children[0].Rule != "Ident" || astPred.Children[0].Text != "iffy" {
		t.Fatalf("expected exactly 1 child (Ident) with 0 children from &/!: got %+v", astPred.Children)
	}
	// "if" is rejected by !Keyword
	if _, err := Parse(gPred, "", []byte("if"), false); err == nil {
		t.Fatal("expected 'if' to be rejected by !Keyword")
	}

	// 3. Unicode scalar matching: '.', [α-ω], [^0-9], \uXXXX escapes
	gUTF8, err := CompileGrammar(`
Word <- Greek+ NonDigit AnyChar
Greek <- [α-ω]
NonDigit <- [^0-9]
AnyChar <- .
`)
	if err != nil {
		t.Fatalf("CompileGrammar(utf8) failed: %v", err)
	}
	// "αβγ!🚀" -> Greek("α"), Greek("β"), Greek("γ"), NonDigit("!"), AnyChar("🚀")
	uIn := []byte("αβγ!🚀")
	uAST, err := Parse(gUTF8, "", uIn, false)
	if err != nil {
		t.Fatalf("Parse(utf8) failed: %v", err)
	}
	if len(uAST.Children) != 5 || uAST.Children[4].Text != "🚀" || uAST.End != len(uIn) {
		t.Fatalf("utf8 AST mismatch: %+v", uAST)
	}

	// 4. Zero-width repetition guard on ('a'?)* and ('a'?)+
	gZW, err := CompileGrammar(`
StarZW <- ('a'?)*
PlusZW <- ('a'?)+
`)
	if err != nil {
		t.Fatalf("CompileGrammar(zw) failed: %v", err)
	}
	if !reflect.DeepEqual(gZW.NullableNames, []string{"PlusZW", "StarZW"}) {
		t.Fatalf("zw nullable mismatch: %v", gZW.NullableNames)
	}
	zw1, err := Parse(gZW, "StarZW", []byte(""), false)
	if err != nil || zw1.End != 0 {
		t.Fatalf("StarZW on empty failed: %+v %v", zw1, err)
	}
	zw2, err := Parse(gZW, "StarZW", []byte("aaa"), false)
	if err != nil || zw2.End != 3 {
		t.Fatalf("StarZW on aaa failed: %+v %v", zw2, err)
	}
	zw3, err := Parse(gZW, "PlusZW", []byte(""), false)
	if err != nil || zw3.End != 0 {
		t.Fatalf("PlusZW on empty failed: %+v %v", zw3, err)
	}
	zw4, err := Parse(gZW, "PlusZW", []byte("aa"), false)
	if err != nil || zw4.End != 2 {
		t.Fatalf("PlusZW on aa failed: %+v %v", zw4, err)
	}
}

func TestStaticLeftRecursionReject(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"direct", `E <- E '+' '1' / '1'`},
		{"indirect_3cycle", "A <- B / 'x'\nB <- C\nC <- A\n"},
		{"nullable_prefix_indirect", "A <- Opt B\nOpt <- 'a'?\nB <- A / 'b'\n"},
		{"star_prefix_indirect", "A <- ('a'*) B\nB <- A / 'b'\n"},
		{"empty_literal_prefix", "A <- '' A / 'x'\n"},
		{"and_predicate_self", "A <- &A 'a'\n"},
		{"not_predicate_self", "A <- !A 'a'\n"},
		{"transitive_nullable_chain", "S <- N1 N2 S / 'x'\nN1 <- 'a'*\nN2 <- N1 'b'?\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CompileGrammar(tc.src); err == nil {
				t.Fatalf("expected left-recursion rejection for %s", tc.name)
			} else if !strings.Contains(err.Error(), "left recursion") {
				t.Fatalf("expected 'left recursion' in diagnostic, got: %v", err)
			}
		})
	}

	// Right recursion MUST be accepted!
	if _, err := CompileGrammar(`E <- '1' '+' E / '1'`); err != nil {
		t.Fatalf("right recursion should be valid: %v", err)
	}
}

func TestFarthestFailureAndDiagx(t *testing.T) {
	// 1. Farthest failure with multiple expected terminals + EOF
	g, err := CompileGrammar(`
Expr <- Num (('+' / '*') Num)*
Num  <- [0-9]+
`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	_, err = ParseWithSource(g, "", "expr.txt", []byte("1+2x"), false)
	pe, ok := err.(*ParseError)
	if !ok {
		t.Fatalf("expected *ParseError, got %T %v", err, err)
	}
	if pe.Offset != 3 || pe.Line != 1 || pe.Col != 4 {
		t.Fatalf("coord mismatch: offset=%d line=%d col=%d", pe.Offset, pe.Line, pe.Col)
	}
	wantExp := []string{"'*'", "'+'", "EOF", "[0-9]"}
	if !reflect.DeepEqual(pe.Expected, wantExp) {
		t.Fatalf("expected mismatch: got %v, want %v", pe.Expected, wantExp)
	}

	// Verify JSON rendering
	jb, err := jsonx.EncodeCompact(pe.ToJSON())
	if err != nil {
		t.Fatalf("ToJSON encode failed: %v", err)
	}
	wantErrJSON := `{"col":4,"error":"parse_error","expected":["'*'","'+'","EOF","[0-9]"],"line":1,"offset":3}`
	if string(jb) != wantErrJSON {
		t.Fatalf("ParseError JSON mismatch:\n got: %s\nwant: %s", string(jb), wantErrJSON)
	}

	// Verify #19 diagx plain text rendering (no ANSI, proper caret and message)
	rendered := pe.RenderDiagText()
	if strings.Contains(rendered, "\x1b[") {
		t.Fatalf("RenderDiagText must not contain ANSI escapes:\n%s", rendered)
	}
	if !strings.Contains(rendered, "error: parse error: expected '*', '+', EOF, [0-9]") ||
		!strings.Contains(rendered, "--> expr.txt:1:4") ||
		!strings.Contains(rendered, "^") {
		t.Fatalf("unexpected diagx output:\n%s", rendered)
	}

	// 2. Failures inside !e MUST NOT corrupt expected tokens!
	gNot, err := CompileGrammar(`
S <- !'secret' 'ok'
`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	_, err = Parse(gNot, "", []byte("bad"), false)
	peNot, ok := err.(*ParseError)
	if !ok {
		t.Fatalf("expected *ParseError, got %v", err)
	}
	if peNot.Offset != 0 || !reflect.DeepEqual(peNot.Expected, []string{"'ok'"}) {
		t.Fatalf("!e leaked into expected: got offset=%d expected=%v", peNot.Offset, peNot.Expected)
	}

	// 3. Memo interaction: rule fails inside !R first, then fails outside !R at same pos -> MUST still report R's expected!
	gNotMemo, err := CompileGrammar(`
S <- !Bad 'x' / Bad
Bad <- 'a' 'z'
`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	_, err = Parse(gNotMemo, "", []byte("ay"), false)
	peMemo, ok := err.(*ParseError)
	if !ok {
		t.Fatalf("expected *ParseError, got %v", err)
	}
	if peMemo.Offset != 1 || !reflect.DeepEqual(peMemo.Expected, []string{"'z'"}) {
		t.Fatalf("memo suppressed failure lost expected token: offset=%d expected=%v", peMemo.Offset, peMemo.Expected)
	}

	// 4. Multi-line + multi-byte UTF-8 column projection matches #19 diagx
	gML, err := CompileGrammar(`S <- "αβ\nγ" '!'`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	// "αβ\nγ?" -> 'α'(2B) 'β'(2B) '\n'(1B) 'γ'(2B) = byte offset 7, line 2, col 2!
	_, err = Parse(gML, "", []byte("αβ\nγ?"), false)
	peML, ok := err.(*ParseError)
	if !ok {
		t.Fatalf("expected *ParseError, got %v", err)
	}
	if peML.Offset != 7 || peML.Line != 2 || peML.Col != 2 || !reflect.DeepEqual(peML.Expected, []string{"'!'"}) {
		t.Fatalf("multiline UTF-8 coord mismatch: offset=%d line=%d col=%d expected=%v", peML.Offset, peML.Line, peML.Col, peML.Expected)
	}
}

func TestBadGrammarAndInvalidInput(t *testing.T) {
	badGrammars := []struct {
		name string
		src  string
	}{
		{"empty", ""},
		{"comments_only", "   # only comment\n\t"},
		{"duplicate_rule", "A <- 'a'\nA <- 'b'\n"},
		{"undefined_rule", "A <- Missing\n"},
		{"empty_class", "A <- []\n"},
		{"empty_neg_class", "A <- [^]\n"},
		{"reversed_range", "A <- [z-a]\n"},
		{"unclosed_class", "A <- [a-z\n"},
		{"invalid_escape_lit", `A <- '\q'`},
		{"invalid_escape_class", `A <- [\q]`},
		{"truncated_unicode", `A <- '\u12'`},
		{"lone_surrogate", `A <- '\uD800'`},
		{"unclosed_lit", `A <- 'abc`},
		{"empty_parens", `A <- ()`},
		{"trailing_slash", `A <- 'a' /`},
		{"double_star", `A <- 'a'**`},
		{"missing_arrow", `A 'a'`},
		{"extra_semicolon", `A <- 'a';;`},
	}

	for _, tc := range badGrammars {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CompileGrammar(tc.src); err == nil {
				t.Fatalf("expected error for bad grammar %s", tc.name)
			}
		})
	}

	// Invalid UTF-8 grammar
	if _, err := CompileGrammarBytes([]byte{0xFF, 0xFE}); err == nil {
		t.Fatal("expected error for invalid UTF-8 grammar")
	}

	g, err := CompileGrammar(`A <- 'a'`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	// Unknown start rule
	if _, err := Parse(g, "NoSuchRule", []byte("a"), false); err == nil {
		t.Fatal("expected error for unknown start rule")
	}
	// Invalid UTF-8 input
	if _, err := Parse(g, "", []byte{0xC0, 0xAF}, false); err == nil {
		t.Fatal("expected error for invalid UTF-8 input")
	}
}

func TestStressPackratAntiExponential(t *testing.T) {
	// Exact Gate 2 anti-backtracking grammar: O(2^30) without Packrat, O(30) with Packrat!
	g, err := CompileGrammar(`Expr <- '(' Expr ')' '+' Expr / '(' Expr ')' / '1'`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}
	input := []byte(strings.Repeat("(", 30) + "1" + strings.Repeat(")", 30))
	if len(input) != 61 {
		t.Fatalf("expected 61-byte input, got %d", len(input))
	}

	start := time.Now()
	ast, err := Parse(g, "", input, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Packrat parse failed: %v", err)
	}
	if ast.Rule != "Expr" || ast.Start != 0 || ast.End != 61 || ast.Text != string(input) {
		t.Fatalf("unexpected root AST: rule=%q start=%d end=%d", ast.Rule, ast.Start, ast.End)
	}
	if elapsed > time.Second {
		t.Fatalf("Packrat took too long (%v); memoization broken?", elapsed)
	}

	// Verify exact depth 31 down to leaf "1"
	depth := 0
	cur := ast
	for {
		depth++
		if len(cur.Children) == 0 {
			if cur.Text != "1" || cur.Start != 30 || cur.End != 31 {
				t.Fatalf("leaf mismatch: %+v", cur)
			}
			break
		}
		if len(cur.Children) != 1 {
			t.Fatalf("expected 1 child at depth %d, got %d", depth, len(cur.Children))
		}
		cur = cur.Children[0]
	}
	if depth != 31 {
		t.Fatalf("expected nesting depth 31, got %d", depth)
	}
}

func TestStressPEGLinearScaling(t *testing.T) {
	g, err := CompileGrammar(`
List <- '[' Item (',' Item)* ']'
Item <- [0-9]+
`)
	if err != nil {
		t.Fatalf("CompileGrammar failed: %v", err)
	}

	buildList := func(n int) []byte {
		var sb strings.Builder
		sb.Grow(n * 6)
		sb.WriteByte('[')
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString("12345")
		}
		sb.WriteByte(']')
		return []byte(sb.String())
	}

	for _, n := range []int{500, 5000} {
		in := buildList(n)
		ast, err := Parse(g, "", in, false)
		if err != nil {
			t.Fatalf("Parse(N=%d) failed: %v", n, err)
		}
		if ast.Rule != "List" || ast.End != len(in) || len(ast.Children) != n {
			t.Fatalf("N=%d mismatch: end=%d/%d children=%d", n, ast.End, len(in), len(ast.Children))
		}
		jb, err := jsonx.EncodeCompact(ast.ToJSON())
		if err != nil || len(jb) == 0 {
			t.Fatalf("EncodeCompact(N=%d) failed: %v", n, err)
		}
	}
}

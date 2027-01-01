package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// These fixtures deliberately contain only canonical integer/identifier
// spellings and required parentheses (unit, annotations, tuples). MiniML's
// grammar ignores inter-token whitespace; equal complete token sequences
// therefore imply identical ASTs, and comment tokens retain their exact
// anchors without a candidate #92 executable or bundled external parser.
func s94LexFixture(src string) ([]string, error) {
	var tokens []string
	for i := 0; i < len(src); {
		start := i
		switch {
		case strings.ContainsRune(" \t\r\n", rune(src[i])):
			i++
			continue
		case strings.HasPrefix(src[i:], "(*"):
			depth := 1
			i += 2
			for i < len(src) && depth > 0 {
				if strings.HasPrefix(src[i:], "(*") {
					depth++
					i += 2
				} else if strings.HasPrefix(src[i:], "*)") {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth != 0 {
				return nil, fmt.Errorf("unclosed comment at byte %d", start)
			}
		case src[i] == '"':
			i++
			closed := false
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
				} else if src[i] == '"' {
					i++
					closed = true
					break
				} else {
					i++
				}
			}
			if !closed {
				return nil, fmt.Errorf("unclosed string at byte %d", start)
			}
		case s94Word(src[i]):
			i++
			for i < len(src) && s94Word(src[i]) {
				i++
			}
		default:
			i++
			if i < len(src) {
				switch src[start : i+1] {
				case "->", "<>", "<=", ">=", "&&", "||":
					i++
				}
			}
		}
		tokens = append(tokens, src[start:i])
	}
	return tokens, nil
}
func s94Word(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '\''
}

func s94TriviaFixture(i int) string {
	// Five different grammar forms, each with twenty deterministic variations
	// of names, comments (including inner nesting), values, and whitespace.
	c := func(n int) string {
		return fmt.Sprintf("(* file%03d_%d (* level2 (* level3 *) *) 中文 🚀 *)", i, n)
	}
	switch i % 5 {
	case 0:
		return fmt.Sprintf("%s\nlet  calc%d  a %s b = a + %s b * %d %s\n", c(0), i, c(1), c(2), i+1, c(3))
	case 1:
		return fmt.Sprintf("type flag%d = A | B\nlet   calc%d x = match x with\n | %s A -> %s %d\n | %s B -> %d %s\n", i, i, c(0), c(1), i, c(2), i+1, c(3))
	case 2:
		return fmt.Sprintf("module M%d = struct\n  %s\nend\nlet compute%d %s () = if %s true then %d else %d %s\n", i, c(0), i, c(1), c(2), i, i+1, c(3))
	case 3:
		return fmt.Sprintf("let    choose%d %s (flag : bool) = let   x=%s %d in if flag then x else %s %d\n%s\n", i, c(0), c(1), i, c(2), i+1, c(3))
	default:
		return fmt.Sprintf("let pair%d %s x = (x, %s %d)\n%s\nlet text%d = \"(* this is a string *)\" %s\n", i, c(0), c(1), i, c(2), i, c(3))
	}
}

func s94TriviaGate(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s94-trivia")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	var peak uint64
	var dur time.Duration
	inv := 0
	for _, w := range []string{"40", "80", "120"} {
		var files []string
		want := make([][]string, 100)
		first := make([][]byte, 100)
		for i := 0; i < 100; i++ {
			p := filepath.Join(dir, fmt.Sprintf("trivia_%03d.ml", i))
			src := s94TriviaFixture(i)
			if e = s8WriteFile(p, []byte(src)); e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			want[i], e = s94LexFixture(src)
			if e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			files = append(files, p)
		}
		args := append([]string{"fmt", "--print-width", w, "--write"}, files...)
		for pass := 0; pass < 2; pass++ {
			o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 30*time.Second), args...)
			inv++
			dur += o.Duration
			peak = s7MaxU64(peak, o.PeakRSSBytes)
			if o.ExitCode != 0 {
				return s8Fail(fmt.Sprintf("width %s pass %d failed", w, pass+1), inv, peak, dur, o)
			}
			for i, p := range files {
				b, e := os.ReadFile(p)
				if e != nil {
					return s8Fail(e.Error(), inv, peak, dur, o)
				}
				if pass == 0 {
					got, e := s94LexFixture(string(b))
					if e != nil || !slices.Equal(got, want[i]) {
						return s8Fail(fmt.Sprintf("width %s fixture %d changed AST tokens or moved/lost comment anchors", w, i), inv, peak, dur, o)
					}
					first[i] = b
				} else if !bytes.Equal(first[i], b) {
					return s8Fail(fmt.Sprintf("width %s fixture %d not byte-idempotent", w, i), inv, peak, dur, o)
				}
			}
		}
	}
	return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: inv, Message: "100 files × 3 widths × 2 real formatting passes; all token and comment anchors intact, byte-idempotent"}
}

type s94Diag struct {
	Rule, Severity string
	Fixable        bool
	Span           struct {
		File      string `json:"file"`
		StartLine int    `json:"start_line"`
		StartCol  int    `json:"start_col"`
		EndLine   int    `json:"end_line"`
		EndCol    int    `json:"end_col"`
	}
}

const s94LintSrc = `type ab = A | B
let unused_case x = let ignored = 123 in x + 1
let shadow_case x = let x = x + 1 in x + 2
let match_case x = match x with | A -> 1 | A -> 2 | B -> 3
let complexity x = if x then if x then if x then if x then if x then if x then if x then if x then if x then if x then 1 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0
let inc x = x + 1
let eta_case = fun z -> inc z
let same_line (x : bool) (y : bool) = let _ = () in (if not (not (x = true)) then true else false) && (if false then false else (y = true))
`

func s94ExpectedDiags(diags []s94Diag, path, src string, after bool) error {
	type target struct {
		rule           string
		line           int
		region, marker string
		fix            bool
	}
	targets := []target{
		{"L001", 2, "let ignored = 123 in x + 1", "ignored", false},
		{"L002", 3, "let x = x + 1 in x + 2", "x", false},
		{"L003", 4, "| A -> 2", "A", false},
		{"L005", 5, "let complexity", "complexity", false},
	}
	if !after {
		targets = append(targets, []target{
			{"L008", 7, "fun z -> inc z", "fun", true},
			{"L007", 8, "let _ = () in", "_", true},
			{"L004", 8, "if not (not (x = true)) then true else false", "if", true},
			{"L004", 8, "not (not (x = true))", "not", true},
			{"L004", 8, "x = true", "=", true},
			{"L006", 8, "if false then false else (y = true)", "false", true},
			{"L004", 8, "y = true", "=", true},
		}...)
	}
	lines := strings.Split(src, "\n")
	// Position policy: permit an implementation to highlight the responsible
	// token or the containing AST expression, but a range must be nonempty,
	// in-bounds, and point at the right occurrence (not an unrelated line).
	seen := make(map[int]bool)
	for _, d := range diags {
		s := d.Span
		if filepath.Base(s.File) != filepath.Base(path) || s.StartLine < 1 || s.StartLine > len(lines) || s.EndLine != s.StartLine || s.StartCol < 1 || s.EndCol <= s.StartCol || s.EndCol > utf8.RuneCountInString(lines[s.StartLine-1])+1 || d.Severity != "warning" {
			return fmt.Errorf("bad diagnostic span/severity %+v", d)
		}
		found := false
		for i, t := range targets {
			if seen[i] || t.rule != d.Rule || t.line != s.StartLine || t.fix != d.Fixable {
				continue
			}
			line := lines[t.line-1]
			off := strings.Index(line, t.region)
			if off < 0 {
				continue
			}
			marker := off + strings.Index(t.region, t.marker) + 1
			if t.rule == "L002" {
				marker = off + 5
			} // shadowed identifier, not 'x' in a later use
			if s.StartCol <= marker && s.EndCol >= marker+len(t.marker) {
				seen[i] = true
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unexpected/unanchored diagnostic %+v", d)
		}
	}
	for i, t := range targets {
		if !seen[i] {
			return fmt.Errorf("missing %s at line %d: %s", t.rule, t.line, t.region)
		}
	}
	return nil
}

// Validate the small rewritten expression independently, preserving its
// typed parameter list. Parentheses around x/y or their conjunction are
// optional. The fixture has exactly one eta-reducible binding and one
// line with overlapping fixes plus an independent fix on that same line.
func s94FixedSource(src string) bool {
	expected := strings.Replace(s94LintSrc, "fun z -> inc z", "inc", 1)
	expected = strings.Replace(expected, "let _ = () in (if not (not (x = true)) then true else false) && (if false then false else (y = true))", "x && y", 1)
	want, e := s94LexFixture(expected)
	if e != nil {
		return false
	}
	got, e := s94LexFixture(src)
	if e != nil {
		return false
	}
	if slices.Equal(got, want) {
		return true
	}
	// Accept extra grouping only in the final boolean expression. Parse its
	// conjunction and parentheses, rather than deleting unmatched parentheses.
	i := slices.Index(want, "same_line")
	if i < 0 {
		return false
	}
	end := i
	for end < len(want) && want[end] != "=" {
		end++
	}
	end++
	if end > len(got) || !slices.Equal(want[:end], got[:end]) {
		return false
	}
	j := end
	var parse func() ([]string, bool)
	parse = func() ([]string, bool) {
		if j >= len(got) {
			return nil, false
		}
		var vals []string
		if got[j] == "(" {
			j++
			var ok bool
			vals, ok = parse()
			if !ok || j >= len(got) || got[j] != ")" {
				return nil, false
			}
			j++
		} else if got[j] == "x" || got[j] == "y" {
			vals = []string{got[j]}
			j++
		} else {
			return nil, false
		}
		if j < len(got) && got[j] == "&&" {
			j++
			right, ok := parse()
			if !ok {
				return nil, false
			}
			vals = append(vals, right...)
		}
		return vals, true
	}
	vals, ok := parse()
	return ok && j == len(got) && slices.Equal(vals, []string{"x", "y"})
}

func s94LintGate(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s94-lint")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	p := filepath.Join(dir, "all.ml")
	if e = s8WriteFile(p, []byte(s94LintSrc)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	var peak uint64
	var dur time.Duration
	inv := 0
	for _, pass := range []string{"before", "fix", "after", "format"} {
		args := []string{"lint", "--json", p}
		if pass == "fix" {
			args = []string{"lint", "--fix", "--json", p}
		} else if pass == "format" {
			args = []string{"fmt", p}
		}
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), args...)
		inv++
		dur += o.Duration
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		if o.ExitCode != 0 {
			return s8Fail(pass+" failed", inv, peak, dur, o)
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return s8Fail(e.Error(), inv, peak, dur, o)
		}
		if pass == "before" || pass == "after" {
			var d []s94Diag
			if e = json.Unmarshal(o.Stdout, &d); e != nil {
				return s8Fail(e.Error(), inv, peak, dur, o)
			}
			if e = s94ExpectedDiags(d, p, string(b), pass == "after"); e != nil {
				return s8Fail(e.Error(), inv, peak, dur, o)
			}
		}
		if pass != "before" && !s94FixedSource(string(b)) {
			return s8Fail("fix altered unaffected tokens/types or did not simplify the eta and boolean expressions correctly", inv, peak, dur, o)
		}
	}
	return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: inv, Message: "all eight rules with anchored spans; overlapping and disjoint auto-fixes produce the typed expected program"}
}

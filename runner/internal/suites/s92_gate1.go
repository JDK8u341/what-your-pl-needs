package suites

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const s92GoodProgram = `type 'a items = Nil | Cons of 'a * 'a items
type point = { x: int; y: int }
module Lib = struct
  let id x = x
end
let id x = x
let compose f g x = f (g x)
let rec map f xs = match xs with | Nil -> Nil | Cons (x, rest) -> Cons (f x, map f rest)
let p = {x=1; y=2}
let use = (Lib.id 1, Lib.id true)
module A = struct type y = int type x = y end
module B = struct type x = bool type y = x end
`

const s92Errors = `type color = Red | Green | Blue
let score c =
  match c with
  | Red -> 1
  | Green -> 2
let redundant c = match c with | Red -> 1 | Red -> 2 | Green -> 3 | Blue -> 4
let bad = fun x -> x x
let r = (fun x -> x) (fun y -> y)
let use = (r 1, r true)
let wrong = 1 + false
let missing = unknown_var
let recovered = 42
`

type s92Diagnostic struct {
	Code, Severity, Counterexample string
	Span                           struct {
		File      string `json:"file"`
		StartLine int    `json:"start_line"`
		StartCol  int    `json:"start_col"`
		EndLine   int    `json:"end_line"`
		EndCol    int    `json:"end_col"`
	}
}
type s92Check struct {
	OK          *bool                         `json:"ok"`
	Bindings    []struct{ Name, Type string } `json:"bindings"`
	Diagnostics []s92Diagnostic               `json:"diagnostics"`
}

func (d s92Diagnostic) excerpt(path, src string) (string, bool) {
	s := d.Span
	lines := strings.Split(src, "\n")
	// All diagnostic fixture text is ASCII; lines and scalar columns are 1-based,
	// and span ends are exclusive, just as #19 diagx.
	if filepath.Base(s.File) != filepath.Base(path) || s.StartLine < 1 || s.StartLine > len(lines) || s.EndLine < s.StartLine || s.EndLine > len(lines) || s.StartCol < 1 || s.StartCol > len(lines[s.StartLine-1])+1 || s.EndCol < 1 || s.EndCol > len(lines[s.EndLine-1])+1 {
		return "", false
	}
	if s.StartLine == s.EndLine {
		if s.EndCol <= s.StartCol {
			return "", false
		}
		return lines[s.StartLine-1][s.StartCol-1 : s.EndCol-1], true
	}
	parts := []string{lines[s.StartLine-1][s.StartCol-1:]}
	parts = append(parts, lines[s.StartLine:s.EndLine-1]...)
	parts = append(parts, lines[s.EndLine-1][:s.EndCol-1])
	return strings.Join(parts, "\n"), true
}
func s92RequireErrors(raw []byte, path, src string) error {
	var result s92Check
	if e := json.Unmarshal(raw, &result); e != nil || result.OK == nil || *result.OK {
		return fmt.Errorf("expected failed structured check: %v", e)
	}
	type need struct {
		code           string
		line           int
		region, anchor string
	}
	wants := []need{
		{"E_NON_EXHAUSTIVE", 3, "match c with\n  | Red -> 1\n  | Green -> 2", "match"},
		{"W_REDUNDANT_ARM", 6, "| Red -> 2", "Red"},
		{"E_OCCURS_CHECK", 7, "x x", "x"},
		{"E_TYPE_MISMATCH", 9, "r true", "true"},
		{"E_TYPE_MISMATCH", 10, "1 + false", "false"},
		{"E_UNBOUND_IDENT", 11, "unknown_var", "unknown_var"},
	}
	seen := map[int]bool{}
	lines := strings.Split(src, "\n")
	for _, d := range result.Diagnostics {
		excerpt, valid := d.excerpt(path, src)
		if !valid {
			return fmt.Errorf("invalid diagnostic span %+v", d)
		}
		for i, w := range wants {
			if seen[i] || d.Span.StartLine != w.line {
				continue
			}
			redundant := w.code == "W_REDUNDANT_ARM"
			if redundant {
				if !((d.Code == "W_REDUNDANT_ARM" && d.Severity == "warning") || (d.Code == "E_REDUNDANT_ARM" && d.Severity == "error")) {
					continue
				}
			} else if d.Code != w.code || d.Severity != "error" {
				continue
			}
			// The span must lie within the exact offending construct; highlighting
			// its principal token rather than the whole AST node is also valid.
			start := strings.Index(lines[w.line-1]+"\n"+strings.Join(lines[w.line:], "\n"), w.region)
			if start < 0 {
				continue
			}
			if d.Span.StartCol-1 < start || !strings.Contains(w.region, excerpt) || !strings.Contains(excerpt, w.anchor) {
				continue
			}
			if d.Span.EndLine == w.line && d.Span.EndCol-1 > start+len(w.region) {
				continue
			}
			if w.code == "E_NON_EXHAUSTIVE" && d.Counterexample != "Blue" {
				return fmt.Errorf("expected actual counterexample Blue, got %q", d.Counterexample)
			}
			seen[i] = true
			break
		}
	}
	for i, w := range wants {
		if !seen[i] {
			return fmt.Errorf("missing %s at line %d (%s)", w.code, w.line, w.region)
		}
	}
	for _, b := range result.Bindings {
		if b.Name == "recovered" && b.Type == "int" {
			return nil
		}
	}
	return fmt.Errorf("type-checker did not recover after independent errors")
}
func s92Gate1(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s92-conformance")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	var inv int
	var dur time.Duration
	var peak uint64
	call := func(args ...string) SubprocessOutcome {
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), args...)
		inv++
		dur += o.Duration
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}
	fail := func(s string, o SubprocessOutcome) CustomRunResult { return s8Fail(s, inv, peak, dur, o) }
	// 128 nested comment levels, real recursive ADT matching, records and a
	// module-qualified identity. Canonical variables normalize left-to-right.
	good := strings.Repeat("(*", 128) + " deep " + strings.Repeat("*)", 128) + "\n" + s92GoodProgram
	p := filepath.Join(dir, "good.ml")
	if e = s8WriteFile(p, []byte(good)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	out := call("check", "--format", "json", p)
	types := map[string]string{"id": "'a -> 'a", "compose": "('a -> 'b) -> ('c -> 'a) -> 'c -> 'b", "map": "('a -> 'b) -> 'a items -> 'b items", "p": "point", "use": "int * bool"}
	obj, e := s8ParseJSONObject(out.Stdout)
	if e == nil {
		e = s92MatchTypes(obj, types)
	}
	if out.ExitCode != 0 || e != nil {
		return fail(fmt.Sprintf("principal types: %v", e), out)
	}
	// Independently test infer's exact text contract without imposing binding
	// enumeration order on the JSON check.
	out = call("infer", p)
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out.Stdout)), "\n") {
		name, typ, ok := strings.Cut(line, " : ")
		if !ok || got[name] != "" {
			return fail("invalid or duplicate infer text line", out)
		}
		got[name] = typ
	}
	if out.ExitCode != 0 || len(got) != len(types) {
		return fail("wrong infer binding count", out)
	}
	for name, typ := range types {
		if got[name] != typ {
			return fail(fmt.Sprintf("infer %s expected %q, got %q", name, typ, got[name]), out)
		}
	}
	p = filepath.Join(dir, "errors.ml")
	if e = s8WriteFile(p, []byte(s92Errors)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	out = call("check", "--format", "json", p)
	if out.ExitCode != 1 {
		return fail("multi-error fixture should exit 1", out)
	}
	if e = s92RequireErrors(out.Stdout, p, s92Errors); e != nil {
		return fail(e.Error(), out)
	}
	cycle := "(* diagnostic should not point here *)\ntype foo = bar\ntype bar = foo\n"
	p = filepath.Join(dir, "cycle.ml")
	if e = s8WriteFile(p, []byte(cycle)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	out = call("check", "--format", "json", p)
	var tc s92Check
	if out.ExitCode != 1 || json.Unmarshal(out.Stdout, &tc) != nil || tc.OK == nil || *tc.OK {
		return fail("cyclic aliases must fail", out)
	}
	found := false
	for _, d := range tc.Diagnostics {
		if d.Code != "E_CYCLIC_TYPE" || d.Severity != "error" {
			continue
		}
		excerpt, ok := d.excerpt(p, cycle)
		if ok && d.Span.StartLine >= 2 && (strings.Contains(excerpt, "foo") || strings.Contains(excerpt, "bar")) {
			found = true
		}
	}
	if !found {
		return fail("missing cycle diagnostic anchored on participating alias", out)
	}
	// MiniML opens existing modules sequentially; a forward cyclic import
	// cannot succeed. A declaration-graph front end may detect the cycle
	// before resolving opens, or reject an unresolved forward open.
	modules := "module A = struct open B end\nmodule B = struct open A end\n"
	mp := filepath.Join(dir, "module-cycle.ml")
	if e = s8WriteFile(mp, []byte(modules)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	out = call("check", "--format", "json", mp)
	tc = s92Check{}
	if out.ExitCode != 1 || json.Unmarshal(out.Stdout, &tc) != nil || tc.OK == nil || *tc.OK {
		return fail("cyclic module imports must fail", out)
	}
	found = false
	for _, d := range tc.Diagnostics {
		if d.Severity != "error" || (d.Code != "E_UNBOUND_MODULE" && d.Code != "E_CYCLIC_MODULE") {
			continue
		}
		excerpt, ok := d.excerpt(mp, modules)
		if ok && (strings.Contains(excerpt, "open") || excerpt == "A" || excerpt == "B") {
			found = true
		}
	}
	if !found {
		return fail("missing diagnostic on mutually dependent module opens", out)
	}
	out = call("check", "--bogus", p)
	if out.ExitCode != 2 || len(out.Stderr) == 0 {
		return fail("bad flag must exit 2 with diagnostic", out)
	}
	return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: inv, Message: "128 nested comments, exact principal types and infer output, six anchored diagnostics with recovery, type-alias cycle, mutually dependent module opens and invalid flag"}
}

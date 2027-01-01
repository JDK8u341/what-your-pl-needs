package cstlintx

import (
	"reflect"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
)

func TestCSTFmtCommentsAndIdempotence(t *testing.T) {
	src := `(* top (* nested *) comment *)
type 'a list = Nil | Cons of 'a * 'a list (* trailing type *)

let rec map (* param comment *) f xs =
  match xs with
  | Nil -> Nil (* empty *)
  | Cons (h, t) -> (* before body *) Cons (f h, map f t)

let calc a b = (a + (* inline op *) b) * 2
(* eof comment *)
`
	origComments := ExtractComments(src)
	for _, w := range []int{40, 80, 120} {
		f1, err := FormatSource(src, w)
		if err != nil {
			t.Fatalf("FormatSource(w=%d): %v", w, err)
		}
		f2, err := FormatSource(f1, w)
		if err != nil {
			t.Fatalf("FormatSource 2nd pass(w=%d): %v", w, err)
		}
		if f1 != f2 {
			t.Fatalf("not idempotent at width=%d:\n---PASS1---\n%s\n---PASS2---\n%s", w, f1, f2)
		}
		c1 := ExtractComments(f1)
		if !reflect.DeepEqual(c1, origComments) {
			t.Fatalf("comment mismatch at width=%d:\ngot:  %#v\nwant: %#v", w, c1, origComments)
		}
		_, errs := minimlx.ParseProgram(f1)
		if len(errs) > 0 {
			t.Fatalf("formatted output failed parse at width=%d: %+v\n%s", w, errs, f1)
		}
	}
}

func TestLint8RulesAndSameLineAutoFix(t *testing.T) {
	src := `
type ab = A | B

let test_all x =
  let unused = 123 in
  let x = x + 1 in
  let _ = () in
  let f = fun z -> abs z in
  let cond = if not (not ((x > 0) = true)) then true else false in
  let c2 = if true then 10 else 20 in
  let m = match A with | A -> 1 | A -> 2 | B -> 3 in
  let big a = if a > 1 then if a > 2 then if a > 3 then if a > 4 then if a > 5 then if a > 6 then if a > 7 then if a > 8 then if a > 9 then if a > 10 then 1 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0 else 0 in
  (f c2) + m + (if cond then 1 else 0) + (big x)
`
	diags, err := LintSource(src, LintOptions{File: "all.ml", MaxComplexity: 10})
	if err != nil {
		t.Fatalf("LintSource: %v", err)
	}
	seen := map[string]bool{}
	for _, d := range diags {
		seen[d.Rule] = true
	}
	for _, r := range []string{"L001", "L002", "L003", "L004", "L005", "L006", "L007", "L008"} {
		if !seen[r] {
			t.Errorf("missing expected lint rule %s (got %+v)", r, seen)
		}
	}

	fixed, applied, err := ApplyFixes(src, LintOptions{File: "all.ml", MaxComplexity: 10})
	if err != nil {
		t.Fatalf("ApplyFixes: %v", err)
	}
	if applied == 0 {
		t.Fatal("expected auto-fixes to apply")
	}
	afterDiags, err := LintSource(fixed, LintOptions{File: "all.ml", MaxComplexity: 10})
	if err != nil {
		t.Fatalf("LintSource after fix: %v", err)
	}
	for _, d := range afterDiags {
		if d.Fixable {
			t.Fatalf("remaining fixable diagnostic after ApplyFixes: %+v\nFixed:\n%s", d, fixed)
		}
	}
}

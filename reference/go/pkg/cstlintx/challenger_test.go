package cstlintx

import (
	"reflect"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
)

func TestChallengerCSTNestedCommentsInExprAndMatchIdempotent(t *testing.T) {
	src := `
type 'a tree = Leaf | Node of 'a tree * 'a * 'a tree

let eval_expr a b =
  a + (* (* inner1 *) outer1 *) b * (* (* inner2 *) outer2 *) (a - (* (* inner3 *) *) b)

let rec sum_tree t =
  match t with
  | (* (* arm1 *) comment *) Leaf -> (* (* ret1 *) *) 0
  | (* (* arm2 *) *) Node (l, v, r) -> (* (* body *) *) v + (* (* add *) *) (sum_tree l) + (sum_tree r)
`
	origAST, origErrs := minimlx.ParseProgram(src)
	if len(origErrs) > 0 {
		t.Fatalf("orig parse errors: %+v", origErrs)
	}
	origComments := ExtractComments(src)
	if len(origComments) != 8 {
		t.Fatalf("expected 8 comments, got %d: %v", len(origComments), origComments)
	}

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
		if c1 := ExtractComments(f1); !reflect.DeepEqual(c1, origComments) {
			t.Fatalf("lost/reordered comments at width=%d:\ngot:  %#v\nwant: %#v", w, c1, origComments)
		}
		ast1, errs1 := minimlx.ParseProgram(f1)
		if len(errs1) > 0 {
			t.Fatalf("formatted code failed parse at width=%d: %+v\n%s", w, errs1, f1)
		}
		if len(ast1.Decls) != len(origAST.Decls) {
			t.Fatalf("AST decl count mismatch: %d vs %d", len(ast1.Decls), len(origAST.Decls))
		}
	}
}

func TestChallengerLintSameLineMultiFixReverseOffset(t *testing.T) {
	// Multiple fixable smells on the same line (overlapping + non-overlapping!)
	src := `let check x y = let _ = () in (if not (not (x = true)) then true else false) && (if false then false else (y = true))
`
	fixed, applied, err := ApplyFixes(src, LintOptions{File: "same_line.ml"})
	if err != nil {
		t.Fatalf("ApplyFixes: %v", err)
	}
	if applied == 0 {
		t.Fatal("expected fixes to be applied")
	}
	tc := minimlx.TypeCheck("same_line.ml", fixed)
	if !tc.OK {
		t.Fatalf("fixed code failed typecheck: %+v\nfixed:\n%s", tc.Diagnostics, fixed)
	}
	rem, err := LintSource(fixed, LintOptions{File: "same_line.ml"})
	if err != nil {
		t.Fatalf("LintSource after fix: %v", err)
	}
	for _, d := range rem {
		if d.Fixable {
			t.Fatalf("remaining fixable lint after ApplyFixes: %+v\nfixed:\n%s", d, fixed)
		}
	}
}

package minimlx

import (
	"bytes"
	"strings"
	"testing"
)

func TestMiniMLPolymorphicLetADTAndModules(t *testing.T) {
	src := `
(* nested (* comment *) here *)
type 'a list = Nil | Cons of 'a * 'a list
type point = { x: int; y: int }

module Math = struct
  let inc x = x + 1
end

let id x = x
let compose f g x = f (g x)
let rec map f xs =
  match xs with
  | Nil -> Nil
  | Cons (h, t) -> Cons (f h, map f t)

let p = { x = Math.inc 1; y = 2 }
let px = p.x
`
	res := TypeCheck("test.ml", src)
	if !res.OK {
		t.Fatalf("expected OK, got diags: %+v", res.Diagnostics)
	}
	want := map[string]string{
		"id":      "'a -> 'a",
		"compose": "('a -> 'b) -> ('c -> 'a) -> 'c -> 'b",
		"map":     "('a -> 'b) -> 'a list -> 'b list",
		"p":       "point",
		"px":      "int",
	}
	for _, b := range res.Bindings {
		if w, ok := want[b.Name]; ok && b.Type != w {
			t.Errorf("binding %s = %q, want %q", b.Name, b.Type, w)
		}
	}
}

func TestMiniMLOccursCheckValueRestrictionAndMaranget(t *testing.T) {
	// 1. Occurs check
	r1 := TypeCheck("occ.ml", `let bad x = x x`)
	if r1.OK || len(r1.Diagnostics) == 0 || r1.Diagnostics[0].Code != "E_OCCURS_CHECK" {
		t.Fatalf("expected E_OCCURS_CHECK, got %+v", r1.Diagnostics)
	}

	// 2. Value restriction
	r2 := TypeCheck("vr.ml", `
type 'a box = Box of 'a
let mk () = Box (fun x -> x)
let b = mk ()
let bad = match b with Box f -> (f 1, f true)
`)
	if r2.OK {
		t.Fatal("expected value restriction failure when using non-value b polymorphically")
	}

	// 3. Maranget exhaustiveness & redundant arm
	r3 := TypeCheck("pat.ml", `
type 'a list = Nil | Cons of 'a * 'a list
let f xs =
  match xs with
  | Nil -> 0
  | Cons (_, Cons (_, _)) -> 2
  | Cons (_, Cons (_, _)) -> 3
`)
	if r3.OK {
		t.Fatal("expected E_NON_EXHAUSTIVE")
	}
	hasRedundant := false
	hasNonExh := false
	for _, d := range r3.Diagnostics {
		if d.Code == "W_REDUNDANT_ARM" {
			hasRedundant = true
		}
		if d.Code == "E_NON_EXHAUSTIVE" {
			hasNonExh = true
			if !strings.Contains(d.Counterexample, "Cons") || !strings.Contains(d.Counterexample, "Nil") {
				t.Errorf("unexpected counterexample: %q", d.Counterexample)
			}
		}
	}
	if !hasRedundant || !hasNonExh {
		t.Fatalf("expected both W_REDUNDANT_ARM and E_NON_EXHAUSTIVE, got %+v", r3.Diagnostics)
	}
}

func TestMiniMLMultiErrorRecoveryAndCycle(t *testing.T) {
	src := `let a = 1 + true
let b = unknown_var
`
	res := TypeCheck("multi.ml", src)
	if res.OK || len(res.Diagnostics) < 2 {
		t.Fatalf("expected >=2 diagnostics with multi-error recovery, got %+v", res.Diagnostics)
	}
	if res.Diagnostics[0].Span.StartLine != 1 || res.Diagnostics[1].Span.StartLine != 2 {
		t.Fatalf("unexpected span lines: %+v", res.Diagnostics)
	}

	cyc := TypeCheck("cyc.ml", `
type a = b
type b = a
`)
	if cyc.OK {
		t.Fatal("expected cyclic type alias rejection")
	}

	var out, errBuf bytes.Buffer
	code := CLI([]string{"check", "--format", "json", "nonexistent.ml"}, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 on missing file, got %d", code)
	}
}

package minimlx

import (
	"strings"
	"testing"
)

// TestChallengerMiniMLQualifiedModuleScopeIsolation probes Mod.outer_binding when
// outer_binding exists in the enclosing scope (must fail E_UNBOUND_IDENT, NOT leak
// through modEnv.Parent!).
func TestChallengerMiniMLQualifiedModuleScopeIsolation(t *testing.T) {
	srcVal := `
let outer_binding = 42
module Mod = struct
  let inner = 1
end
let bad = Mod.outer_binding
`
	res := TypeCheck("qual_leak.ml", srcVal)
	if res.OK {
		t.Fatalf("Mod.outer_binding should fail E_UNBOUND_IDENT when outer_binding is only in enclosing scope, got bindings=%+v", res.Bindings)
	}
	foundUnbound := false
	for _, d := range res.Diagnostics {
		if d.Code == "E_UNBOUND_IDENT" {
			foundUnbound = true
		}
	}
	if !foundUnbound {
		t.Fatalf("expected E_UNBOUND_IDENT for Mod.outer_binding, got %+v", res.Diagnostics)
	}

	srcCtor := `
type outer_t = OuterCtor of int
module Mod = struct
  let x = 1
end
let bad = Mod.OuterCtor 5
`
	resCtor := TypeCheck("qual_ctor_leak.ml", srcCtor)
	if resCtor.OK {
		t.Fatalf("Mod.OuterCtor should fail E_UNBOUND_CTOR when OuterCtor is only in enclosing scope")
	}

	srcTy := `
type outer_t = int
module Mod = struct
  let x = 1
end
let bad (y : Mod.outer_t) = y
`
	resTy := TypeCheck("qual_type_leak.ml", srcTy)
	if resTy.OK {
		t.Fatalf("Mod.outer_t should fail E_UNBOUND_TYPE when outer_t is only in enclosing scope")
	}
}

func TestChallengerMiniMLOccursCheckAndMarangetWitness(t *testing.T) {
	// Occurs check: fun x -> x x
	res := TypeCheck("occurs.ml", `let f = fun x -> x x`)
	if res.OK {
		t.Fatal("fun x -> x x must fail occurs check")
	}
	hasOccurs := false
	for _, d := range res.Diagnostics {
		if d.Code == "E_OCCURS_CHECK" {
			hasOccurs = true
		}
	}
	if !hasOccurs {
		t.Fatalf("expected E_OCCURS_CHECK, got %+v", res.Diagnostics)
	}

	// Maranget witness on nested pair of bool * 'a option
	resMat := TypeCheck("maranget.ml", `
type 'a opt = None | Some of 'a
let g p =
  match p with
  | (true, None) -> 1
  | (true, Some _) -> 2
  | (false, None) -> 3
`)
	if resMat.OK {
		t.Fatal("expected E_NON_EXHAUSTIVE on missing (false, Some _)")
	}
	foundWitness := false
	for _, d := range resMat.Diagnostics {
		if d.Code == "E_NON_EXHAUSTIVE" && strings.Contains(d.Counterexample, "false") && strings.Contains(d.Counterexample, "Some") {
			foundWitness = true
		}
	}
	if !foundWitness {
		t.Fatalf("expected counterexample containing (false, Some _), got %+v", resMat.Diagnostics)
	}
}

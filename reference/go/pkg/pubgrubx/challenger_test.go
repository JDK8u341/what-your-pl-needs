package pubgrubx

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestChallengerPubGrubSatisfiableNegativeDerivationNarrowing probes resolveConflict
// when a derivation at level 2 narrows a package whose AddedTerm had versions outside `t`,
// after level 1 already narrowed that package partially.
//
// Graph:
//
//	app@0.1.0 -> a >=1.0.0, c >=1.0.0, p >=1.0.0
//	a@2.0.0   -> p <3.0.0 || >3.0.0   (allows {1.0.0, 2.0.0, 4.0.0})
//	a@1.0.0   -> p >=3.0.0             (allows {3.0.0, 4.0.0})
//	c@1.0.0, c@2.0.0 -> p <=3.0.0, q =1.0.0
//	p@1.0.0, p@2.0.0 -> q >=2.0.0
//	p@3.0.0, p@4.0.0 -> (no deps)
//	q@1.0.0, q@2.0.0 -> (no deps)
//
// Satisfiable solution exists: a=1.0.0, c=2.0.0, p=3.0.0 (or 4.0.0), q=1.0.0!
// Buggy resolveConflict uses sat.Allowed.Difference(t.allowedSet()) which is empty
// when sat.Allowed ⊆ t, dropping the remainder `p = 3.0.0` and learning {c in [1.0,2.0]},
// which falsely declares the graph UNSAT!
func TestChallengerPubGrubSatisfiableNegativeDerivationNarrowing(t *testing.T) {
	mp := &memProvider{
		pkgs: map[string]map[string][]DepSpec{
			"app": {
				"0.1.0": {
					{Pkg: "a", Set: mustC(">=1.0.0")},
					{Pkg: "c", Set: mustC(">=1.0.0")},
					{Pkg: "p", Set: mustC(">=1.0.0")},
				},
			},
			"a": {
				"2.0.0": {{Pkg: "p", Set: mustC("<3.0.0 || >3.0.0")}},
				"1.0.0": {{Pkg: "p", Set: mustC(">=3.0.0")}},
			},
			"c": {
				"2.0.0": {{Pkg: "p", Set: mustC("<=3.0.0")}, {Pkg: "q", Set: mustC("=1.0.0")}},
				"1.0.0": {{Pkg: "p", Set: mustC("<=3.0.0")}, {Pkg: "q", Set: mustC("=1.0.0")}},
			},
			"p": {
				"1.0.0": {{Pkg: "q", Set: mustC(">=2.0.0")}},
				"2.0.0": {{Pkg: "q", Set: mustC(">=2.0.0")}},
				"3.0.0": nil,
				"4.0.0": nil,
			},
			"q": {
				"1.0.0": nil,
				"2.0.0": nil,
			},
		},
	}

	res, err := Solve("app", SemVer{0, 1, 0, nil, "", "0.1.0"}, mp)
	if err != nil {
		t.Fatalf("satisfiable diamond/chain graph falsely returned UNSAT: %v", err)
	}
	got := map[string]string{}
	for _, pkg := range res.Packages {
		got[pkg.Name] = pkg.Version.String()
	}
	if got["a"] != "1.0.0" || got["q"] != "1.0.0" || (got["p"] != "3.0.0" && got["p"] != "4.0.0") {
		t.Fatalf("invalid resolution for satisfiable graph: %+v", got)
	}
}

func TestChallengerPubGrub100VersionBacktrackingCliffSATAndUNSAT(t *testing.T) {
	// SAT cliff: a has 100 versions: 2.0.0..101.0.0 all depend on c ^1.0.0 (conflict with b -> c ^2.0.0),
	// while a@1.0.0 depends on c ^2.0.0 (satisfiable!).
	aVers := map[string][]DepSpec{
		"1.0.0": {{Pkg: "c", Set: mustC("^2.0.0")}},
	}
	for i := 2; i <= 101; i++ {
		aVers[fmt.Sprintf("%d.0.0", i)] = []DepSpec{{Pkg: "c", Set: mustC("^1.0.0")}}
	}
	mpSAT := &memProvider{
		pkgs: map[string]map[string][]DepSpec{
			"app": {"0.1.0": {{Pkg: "a", Set: mustC(">=1.0.0")}, {Pkg: "b", Set: mustC(">=1.0.0")}}},
			"a":   aVers,
			"b":   {"1.0.0": {{Pkg: "c", Set: mustC("^2.0.0")}}},
			"c":   {"1.0.0": nil, "2.0.0": nil},
		},
	}
	start := time.Now()
	res, err := Solve("app", SemVer{0, 1, 0, nil, "", "0.1.0"}, mpSAT)
	if err != nil {
		t.Fatalf("SAT 100-version cliff failed: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("SAT 100-version cliff took too long: %s", time.Since(start))
	}
	got := map[string]string{}
	for _, p := range res.Packages {
		got[p.Name] = p.Version.String()
	}
	if got["a"] != "1.0.0" || got["c"] != "2.0.0" {
		t.Fatalf("unexpected SAT cliff resolution: %+v", got)
	}

	// UNSAT cliff: 100 versions all incompatible with b
	delete(aVers, "1.0.0")
	start = time.Now()
	_, err = Solve("app", SemVer{0, 1, 0, nil, "", "0.1.0"}, mpSAT)
	if err == nil {
		t.Fatal("expected UNSAT error on 100-version cliff")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("UNSAT 100-version cliff took too long: %s", time.Since(start))
	}
	var cp *ConflictProof
	if !errors.As(err, &cp) {
		t.Fatalf("expected *ConflictProof, got %T", err)
	}

	// Both c major versions exist; neither path alone is a contradiction.
	// A certificate omitting either parent cannot explain the conflict.
	if !slices.Equal(cp.RootCausePackages, []string{"a", "app", "b", "c"}) {
		t.Fatalf("incomplete transitive cause: %v", cp.RootCausePackages)
	}
}

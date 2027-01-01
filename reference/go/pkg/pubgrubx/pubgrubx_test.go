package pubgrubx

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

type memProvider struct {
	pkgs map[string]map[string][]DepSpec
}

func (m *memProvider) Versions(pkg string) ([]SemVer, error) {
	vers := m.pkgs[pkg]
	var out []SemVer
	for vs := range vers {
		sv, err := ParseSemVer(vs)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, nil
}

func (m *memProvider) Dependencies(pkg string, v SemVer) ([]DepSpec, error) {
	return m.pkgs[pkg][v.String()], nil
}

func mustC(s string) VersionSet {
	vs, err := ParseConstraint(s)
	if err != nil {
		panic(err)
	}
	return vs
}

func TestSemVerAndDiamond(t *testing.T) {
	a, _ := ParseSemVer("1.0.0-alpha.1")
	b, _ := ParseSemVer("1.0.0-beta")
	c, _ := ParseSemVer("1.0.0")
	if a.Compare(b) >= 0 || b.Compare(c) >= 0 {
		t.Fatalf("bad prerelease ordering: %s < %s < %s", a, b, c)
	}
	if !mustC("^0.2.3").Contains(SemVer{0, 2, 9, nil, "", "0.2.9"}) || mustC("^0.2.3").Contains(SemVer{0, 3, 0, nil, "", "0.3.0"}) {
		t.Fatal("^0.2.3 rule failed")
	}

	mp := &memProvider{
		pkgs: map[string]map[string][]DepSpec{
			"app": {"0.1.0": {{Pkg: "a", Set: mustC("^1.2.0")}, {Pkg: "b", Set: mustC(">=1.0.0")}}},
			"a":   {"1.2.0": {{Pkg: "c", Set: mustC(">=1.0.0 <1.5.0")}}, "1.3.0": {{Pkg: "c", Set: mustC("^2.0.0")}}},
			"b":   {"1.0.0": {{Pkg: "c", Set: mustC("^1.3.0")}}},
			"c":   {"1.3.5": nil, "1.4.2": nil, "1.5.0": nil, "2.0.0": nil},
		},
	}
	res, err := Solve("app", SemVer{0, 1, 0, nil, "", "0.1.0"}, mp)
	if err != nil {
		t.Fatalf("diamond Solve failed: %v", err)
	}
	got := map[string]string{}
	for _, p := range res.Packages {
		got[p.Name] = p.Version.String()
	}
	if got["a"] != "1.2.0" || got["b"] != "1.0.0" || got["c"] != "1.4.2" {
		t.Fatalf("unexpected diamond resolution: %+v", got)
	}
}

func TestPubGrubBacktrackingCliff100Versions(t *testing.T) {
	aVers := map[string][]DepSpec{}
	for i := 1; i <= 100; i++ {
		aVers[fmt.Sprintf("%d.0.0", i)] = []DepSpec{{Pkg: "c", Set: mustC("^1.0.0")}}
	}
	mp := &memProvider{
		pkgs: map[string]map[string][]DepSpec{
			"app": {"0.1.0": {{Pkg: "a", Set: mustC(">=1.0.0")}, {Pkg: "b", Set: mustC(">=1.0.0")}}},
			"a":   aVers,
			"b":   {"1.0.0": {{Pkg: "c", Set: mustC("^2.0.0")}}},
			"c":   {"1.0.0": nil, "2.0.0": nil},
		},
	}
	start := time.Now()
	_, err := Solve("app", SemVer{0, 1, 0, nil, "", "0.1.0"}, mp)
	dur := time.Since(start)
	if err == nil {
		t.Fatal("expected UNSAT error on 100-version conflict cliff")
	}
	if dur > 2*time.Second {
		t.Fatalf("CDCL took too long (%s) on 100-version cliff", dur)
	}
	var cp *ConflictProof
	if !errors.As(err, &cp) {
		t.Fatalf("expected *ConflictProof, got %T: %v", err, err)
	}
	t.Logf("100-version PubGrub cliff solved in %s, rootCause=%v", dur, cp.RootCausePackages)
}

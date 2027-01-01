package pubgrubx

import (
	"errors"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

var _ = graphx.NewEmptyGraph

// DepSpec specifies a dependency package and its allowed VersionSet.
type DepSpec struct {
	Pkg string
	Set VersionSet
}

// PackageProvider supplies sorted versions and dependency constraints to PubGrub.
type PackageProvider interface {
	Versions(pkg string) ([]SemVer, error) // sorted ascending or arbitrary (solver sorts)
	Dependencies(pkg string, v SemVer) ([]DepSpec, error)
}

// Resolution represents a satisfied dependency assignment.
type ResolvedPkg struct {
	Name    string
	Version SemVer
	Deps    []string
}

type Resolution struct {
	Packages []ResolvedPkg
}

// ConflictProof explains why a dependency graph is unsatisfiable.
type ConflictProof struct {
	RootCausePackages []string
	Derivation        []string
}

func (c *ConflictProof) Error() string {
	return "unsatisfiable dependencies involving: " + strings.Join(c.RootCausePackages, ", ")
}

// Term represents either `pkg in Set` (Positive) or `pkg not in Set` (Negative).
// Internally stored cleanly as `Allowed` set? Wait:
// In PubGrub: Positive(pkg, S) means pkg MUST be in S. Negative(pkg, S) means pkg MUST NOT be in S (i.e. pkg in Complement(S)).
// Using `Positive: bool` + `Set: VersionSet` preserves exact PubGrub incompatibility semantics!
type term struct {
	Pkg      string
	Positive bool // true: must be in Set; false: must NOT be in Set
	Set      VersionSet
}

func (t term) negate() term {
	return term{Pkg: t.Pkg, Positive: !t.Positive, Set: t.Set}
}

func (t term) allowedSet() VersionSet {
	if t.Positive {
		return t.Set
	}
	return t.Set.Complement()
}

// intersectTerms computes the conjunction of two terms on the same package:
// t1 AND t2 -> single term representing both requirements.
func intersectTerms(a, b term) term {
	if a.Positive && b.Positive {
		return term{Pkg: a.Pkg, Positive: true, Set: a.Set.Intersect(b.Set)}
	}
	if !a.Positive && !b.Positive {
		return term{Pkg: a.Pkg, Positive: false, Set: a.Set.Union(b.Set)}
	}
	if a.Positive {
		return term{Pkg: a.Pkg, Positive: true, Set: a.Set.Difference(b.Set)}
	}
	return term{Pkg: a.Pkg, Positive: true, Set: b.Set.Difference(a.Set)}
}

// relation of `allowed` (current partial solution for pkg) to `t`:
// - relSatisfied: allowed \subseteq t.allowedSet()
// - relContradicted: allowed \cap t.allowedSet() == \emptyset
// - relInconclusive: otherwise
type termRel uint8

const (
	relInconclusive termRel = iota
	relSatisfied
	relContradicted
)

func evalTermAgainstAllowed(t term, allowed VersionSet) termRel {
	target := t.allowedSet()
	if allowed.SubsetOf(target) {
		return relSatisfied
	}
	if allowed.Disjoint(target) {
		return relContradicted
	}
	return relInconclusive
}

type incompatCause uint8

const (
	causeRoot incompatCause = iota
	causeDepend
	causeNoVersions
	causeConflict
)

type incompatibility struct {
	ID      int
	Terms   []term
	Cause   incompatCause
	Parent1 int
	Parent2 int
	Desc    string
}

type assignment struct {
	Pkg        string
	Level      int
	IsDecision bool
	Version    SemVer
	Allowed    VersionSet // cumulative allowed VersionSet for Pkg after this assignment
	AddedTerm  term
	Cause      int // incompatibility ID (for derivations)
}

type partialSolution struct {
	assigns []assignment
	level   int
	// latest allowed set per package
	allowed *mapx.Map[string, VersionSet]
	decided *mapx.Map[string, SemVer]
}

func newPartialSolution() *partialSolution {
	return &partialSolution{
		allowed: mapx.NewStringMap[VersionSet](),
		decided: mapx.NewStringMap[SemVer](),
	}
}

func (ps *partialSolution) pkgAllowed(pkg string) VersionSet {
	if s, ok := ps.allowed.Get(pkg); ok {
		return s
	}
	return AnySet()
}

func (ps *partialSolution) addDerivation(pkg string, t term, causeID int) {
	prev := ps.pkgAllowed(pkg)
	next := prev.Intersect(t.allowedSet())
	ps.allowed.Put(pkg, next)
	ps.assigns = append(ps.assigns, assignment{
		Pkg:        pkg,
		Level:      ps.level,
		IsDecision: false,
		Allowed:    next,
		AddedTerm:  t,
		Cause:      causeID,
	})
}

func (ps *partialSolution) addDecision(pkg string, v SemVer) {
	ps.level++
	s := ExactSet(v)
	ps.allowed.Put(pkg, s)
	ps.decided.Put(pkg, v)
	ps.assigns = append(ps.assigns, assignment{
		Pkg:        pkg,
		Level:      ps.level,
		IsDecision: true,
		Version:    v,
		Allowed:    s,
		AddedTerm:  term{Pkg: pkg, Positive: true, Set: s},
		Cause:      -1,
	})
}

func (ps *partialSolution) backjump(targetLevel int) {
	cut := len(ps.assigns)
	for cut > 0 && ps.assigns[cut-1].Level > targetLevel {
		cut--
	}
	ps.assigns = ps.assigns[:cut]
	ps.level = targetLevel
	ps.allowed = mapx.NewStringMap[VersionSet]()
	ps.decided = mapx.NewStringMap[SemVer]()
	for _, a := range ps.assigns {
		ps.allowed.Put(a.Pkg, a.Allowed)
		if a.IsDecision {
			ps.decided.Put(a.Pkg, a.Version)
		}
	}
}

func (ps *partialSolution) satisfierIndex(t term) int {
	target := t.allowedSet()
	// Earliest assignment index at which pkg's cumulative Allowed became a subset of target!
	for i, a := range ps.assigns {
		if a.Pkg == t.Pkg && a.Allowed.SubsetOf(target) {
			return i
		}
	}
	return -1
}

// Solve runs the PubGrub CDCL dependency solver on (rootPkg, rootVer).
func Solve(rootPkg string, rootVer SemVer, provider PackageProvider) (*Resolution, error) {
	if provider == nil {
		return nil, errors.New("pubgrubx: nil provider")
	}

	ps := newPartialSolution()
	var incompats []*incompatibility
	addIncompat := func(inc *incompatibility) int {
		inc.ID = len(incompats)
		incompats = append(incompats, inc)
		return inc.ID
	}

	// Cache sorted versions and dependencies per (pkg, ver)
	verCache := mapx.NewStringMap[[]SemVer]()
	getVersions := func(pkg string) ([]SemVer, error) {
		if vs, ok := verCache.Get(pkg); ok {
			return vs, nil
		}
		vs, err := provider.Versions(pkg)
		if err != nil {
			return nil, err
		}
		cp := make([]SemVer, len(vs))
		copy(cp, vs)
		sortx.SortStable(cp, func(a, b SemVer) int { return a.Compare(b) })
		verCache.Put(pkg, cp)
		return cp, nil
	}

	depAdded := mapx.NewStringMap[bool]() // "pkg@ver" -> already added dep incompats
	addDepIncompats := func(pkg string, v SemVer) error {
		key := pkg + "@" + v.String()
		if _, done := depAdded.Get(key); done {
			return nil
		}
		depAdded.Put(key, true)
		deps, err := provider.Dependencies(pkg, v)
		if err != nil {
			return err
		}

		// Range compression (PubGrub key acceleration for 100-version cliffs!):
		// Find contiguous range of versions of `pkg` around `v` that have identical Dependencies!
		pkgRange := ExactSet(v)
		if allVs, err := getVersions(pkg); err == nil && len(allVs) > 1 {
			vIdx := -1
			for i, av := range allVs {
				if av.Compare(v) == 0 {
					vIdx = i
					break
				}
			}
			if vIdx >= 0 {
				loIdx, hiIdx := vIdx, vIdx
				for loIdx > 0 {
					od, derr := provider.Dependencies(pkg, allVs[loIdx-1])
					if derr != nil || !equalDeps(deps, od) {
						break
					}
					loIdx--
				}
				for hiIdx+1 < len(allVs) {
					od, derr := provider.Dependencies(pkg, allVs[hiIdx+1])
					if derr != nil || !equalDeps(deps, od) {
						break
					}
					hiIdx++
				}
				if loIdx < hiIdx {
					pkgRange = VersionSet{Ranges: []VersionRange{{
						HasMin: true, Min: allVs[loIdx], IncludeMin: true,
						HasMax: true, Max: allVs[hiIdx], IncludeMax: true,
					}}}
				}
			}
		}

		for _, d := range deps {
			if d.Pkg == pkg {
				// Self-dependency check
				if pkgRange.Disjoint(d.Set) {
					addIncompat(&incompatibility{
						Terms: []term{{Pkg: pkg, Positive: true, Set: pkgRange}},
						Cause: causeDepend,
						Desc:  pkg + " " + pkgRange.String() + " has incompatible self-dependency",
					})
				}
				continue
			}
			addIncompat(&incompatibility{
				Terms: []term{
					{Pkg: pkg, Positive: true, Set: pkgRange},
					{Pkg: d.Pkg, Positive: false, Set: d.Set},
				},
				Cause: causeDepend,
				Desc:  pkg + " " + pkgRange.String() + " depends on " + d.Pkg + " " + d.Set.String(),
			})
		}
		return nil
	}

	// Root incompatibility: {rootPkg not in {rootVer}}
	addIncompat(&incompatibility{
		Terms: []term{{Pkg: rootPkg, Positive: false, Set: ExactSet(rootVer)}},
		Cause: causeRoot,
		Desc:  "root package " + rootPkg + " " + rootVer.String(),
	})

	// Unit propagation
	propagate := func(changed *mapx.Map[string, bool]) *incompatibility {
		for changed.Len() > 0 {
			// Pick next changed package
			var curPkg string
			changed.ForEach(func(k string, _ bool) {
				if curPkg == "" {
					curPkg = k
				}
			})
			changed.Delete(curPkg)

			for _, inc := range incompats {
				touches := false
				for _, t := range inc.Terms {
					if t.Pkg == curPkg {
						touches = true
						break
					}
				}
				if !touches {
					continue
				}

				contradicted := false
				inconclusiveIdx := -1
				inconclusiveCount := 0
				for ti, t := range inc.Terms {
					rel := evalTermAgainstAllowed(t, ps.pkgAllowed(t.Pkg))
					if rel == relContradicted {
						contradicted = true
						break
					}
					if rel == relInconclusive {
						inconclusiveIdx = ti
						inconclusiveCount++
						if inconclusiveCount > 1 {
							break
						}
					}
				}
				if contradicted {
					continue
				}
				if inconclusiveCount == 0 {
					return inc // CONFLICT!
				}
				if inconclusiveCount == 1 {
					rem := inc.Terms[inconclusiveIdx]
					derived := rem.negate()
					ps.addDerivation(derived.Pkg, derived, inc.ID)
					changed.Put(derived.Pkg, true)
				}
			}
		}
		return nil
	}

	resolveConflict := func(conflict *incompatibility) (*incompatibility, int, error) {
		cur := conflict
		for {
			// Find latest-satisfied term in `cur`
			latestIdx := -1
			latestTermIdx := -1
			for ti, t := range cur.Terms {
				si := ps.satisfierIndex(t)
				if si > latestIdx {
					latestIdx = si
					latestTermIdx = ti
				}
			}
			if latestIdx < 0 {
				return cur, 0, nil
			}
			sat := ps.assigns[latestIdx]
			if sat.Level == 0 {
				return cur, 0, nil
			}

			// Compute max level among all OTHER terms in `cur`
			prevLevel := 0
			for ti, t := range cur.Terms {
				if ti == latestTermIdx {
					continue
				}
				si := ps.satisfierIndex(t)
				if si >= 0 && ps.assigns[si].Level > prevLevel {
					prevLevel = ps.assigns[si].Level
				}
			}

			if sat.IsDecision || (prevLevel < sat.Level && sat.Level > 1) {
				return cur, prevLevel, nil
			}

			// Resolve `cur` with `sat.Cause`!
			cause := incompats[sat.Cause]
			t := cur.Terms[latestTermIdx]
			// Merge terms of cur (except t) and cause (except derived term for sat.Pkg)
			merged := mapx.NewStringMap[term]()
			addMerged := func(tm term) {
				if existing, ok := merged.Get(tm.Pkg); ok {
					// Inside an incompatibility, multiple terms for same pkg represent conjunction (intersection of allowed-in-incompat, i.e. union? Wait:
					// Incompat {P in A, P in B} means NOT(P in A AND P in B) = P in (A \cap B)!)
					merged.Put(tm.Pkg, intersectTerms(existing, tm))
				} else {
					merged.Put(tm.Pkg, tm)
				}
			}
			for ti, tm := range cur.Terms {
				if ti != latestTermIdx {
					addMerged(tm)
				}
			}
			for _, tm := range cause.Terms {
				if tm.Pkg != sat.Pkg {
					addMerged(tm)
				}
			}
			for _, tm := range cause.Terms {
				if tm.Pkg == sat.Pkg {
					diff := tm.negate().allowedSet().Difference(t.allowedSet())
					if !diff.IsEmpty() {
						addMerged(term{Pkg: sat.Pkg, Positive: false, Set: diff})
					}
					break
				}
			}

			var newTerms []term
			merged.ForEach(func(_ string, tm term) {
				newTerms = append(newTerms, tm)
			})
			sortx.SortStable(newTerms, func(a, b term) int { return strings.Compare(a.Pkg, b.Pkg) })
			newID := addIncompat(&incompatibility{
				Terms:   newTerms,
				Cause:   causeConflict,
				Parent1: cur.ID,
				Parent2: cause.ID,
				Desc:    "conflict resolution",
			})
			cur = incompats[newID]
		}
	}

	// Main PubGrub loop
	changed := mapx.NewStringMap[bool]()
	changed.Put(rootPkg, true)

	for {
		if conflict := propagate(changed); conflict != nil {
			learned, backLevel, err := resolveConflict(conflict)
			if err != nil {
				return nil, err
			}
			if len(learned.Terms) == 0 {
				return nil, buildConflictProof(learned, incompats, ps, rootPkg)
			}
			// Check if learned is already fully satisfied at backLevel (capture proof before backjump!)
			proof := buildConflictProof(learned, incompats, ps, rootPkg)
			ps.backjump(backLevel)
			allSat := true
			for _, tm := range learned.Terms {
				if evalTermAgainstAllowed(tm, ps.pkgAllowed(tm.Pkg)) != relSatisfied {
					allSat = false
					break
				}
			}
			if allSat {
				return nil, proof
			}
			for _, tm := range learned.Terms {
				changed.Put(tm.Pkg, true)
			}
			continue
		}

		// Decision Making: pick undecided package with positive unsatisfied constraint (MRV: fewest allowed versions)
		bestPkg := ""
		var bestVers []SemVer
		bestCount := int(^uint(0) >> 1)

		// Collect candidate packages from `ps.allowed`
		var cands []string
		ps.allowed.ForEach(func(pkg string, _ VersionSet) {
			if _, ok := ps.decided.Get(pkg); !ok {
				cands = append(cands, pkg)
			}
		})
		sortx.SortStable(cands, strings.Compare)

		// Filter to packages that actually have a positive requirement (i.e. allowed != AnySet, or rootPkg)
		var posCands []string
		for _, pkg := range cands {
			allowed := ps.pkgAllowed(pkg)
			// Check if pkg has at least one positive derivation
			hasPos := false
			for _, a := range ps.assigns {
				if a.Pkg == pkg && a.AddedTerm.Positive {
					hasPos = true
					break
				}
			}
			if !hasPos && pkg != rootPkg {
				continue
			}
			if allowed.IsEmpty() {
				// Immediately UNSAT for this pkg
				posCands = []string{pkg}
				break
			}
			posCands = append(posCands, pkg)
		}

		if len(posCands) == 0 {
			// All required packages are decided!
			break
		}

		for _, pkg := range posCands {
			allowed := ps.pkgAllowed(pkg)
			var avail []SemVer
			if pkg == rootPkg {
				if allowed.Contains(rootVer) {
					avail = []SemVer{rootVer}
				}
			} else {
				vs, err := getVersions(pkg)
				if err != nil {
					return nil, err
				}
				for _, v := range vs {
					if allowed.Contains(v) {
						avail = append(avail, v)
					}
				}
			}
			if len(avail) == 0 {
				// No version satisfies `allowed` -> add NoVersions incompatibility linked to pkg's derivations.
				p1, p2 := -1, -1
				for _, a := range ps.assigns {
					if a.Pkg == pkg && a.Cause >= 0 {
						p2 = p1
						p1 = a.Cause
					}
				}
				addIncompat(&incompatibility{
					Terms:   []term{{Pkg: pkg, Positive: true, Set: allowed}},
					Cause:   causeNoVersions,
					Parent1: p1,
					Parent2: p2,
					Desc:    "no versions of " + pkg + " match " + allowed.String(),
				})
				changed.Put(pkg, true)
				bestPkg = ""
				break
			}
			if len(avail) < bestCount {
				bestCount = len(avail)
				bestPkg = pkg
				bestVers = avail
			}
		}

		if changed.Len() > 0 {
			continue
		}
		if bestPkg == "" {
			break
		}

		chosen := bestVers[len(bestVers)-1] // highest allowed version
		ps.addDecision(bestPkg, chosen)
		if bestPkg != rootPkg {
			if err := addDepIncompats(bestPkg, chosen); err != nil {
				return nil, err
			}
		} else {
			if err := addDepIncompats(rootPkg, rootVer); err != nil {
				return nil, err
			}
		}
		changed.Put(bestPkg, true)
		// Also mark any dependency targets of `chosen` as changed so propagation fires!
		if deps, err := provider.Dependencies(bestPkg, chosen); err == nil {
			for _, d := range deps {
				changed.Put(d.Pkg, true)
			}
		}
	}

	// Build Resolution excluding rootPkg (or including resolved dependencies)
	var pkgs []ResolvedPkg
	var names []string
	ps.decided.ForEach(func(k string, _ SemVer) {
		if k != rootPkg {
			names = append(names, k)
		}
	})
	sortx.SortStable(names, strings.Compare)
	for _, nm := range names {
		ver, _ := ps.decided.Get(nm)
		deps, _ := provider.Dependencies(nm, ver)
		var depNames []string
		for _, d := range deps {
			depNames = append(depNames, d.Pkg)
		}
		sortx.SortStable(depNames, strings.Compare)
		pkgs = append(pkgs, ResolvedPkg{Name: nm, Version: ver, Deps: depNames})
	}
	return &Resolution{Packages: pkgs}, nil
}

func equalDeps(a, b []DepSpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Pkg != b[i].Pkg || !a[i].Set.Equal(b[i].Set) {
			return false
		}
	}
	return true
}

func buildConflictProof(root *incompatibility, all []*incompatibility, ps *partialSolution, rootPkg string) *ConflictProof {
	pkgSet := mapx.NewStringMap[bool]()
	pkgSet.Put(rootPkg, true)
	var deriv []string
	visited := mapx.New[int, bool](func(k int) uint64 { return uint64(k) }, func(a, b int) bool { return a == b })
	var walk func(inc *incompatibility)
	walk = func(inc *incompatibility) {
		if inc == nil {
			return
		}
		if _, ok := visited.Get(inc.ID); ok {
			return
		}
		visited.Put(inc.ID, true)
		for _, t := range inc.Terms {
			pkgSet.Put(t.Pkg, true)
			// A learned clause alone can omit the package that established
			// a premise. Visit the derivation of every satisfied term, not
			// just one hop from the final conflict.
			if si := ps.satisfierIndex(t); si >= 0 {
				cause := ps.assigns[si].Cause
				if cause >= 0 && cause < len(all) && cause != inc.ID {
					walk(all[cause])
				}
			}
		}
		if inc.Cause == causeConflict || inc.Cause == causeNoVersions {
			if inc.Parent1 >= 0 && inc.Parent1 < len(all) {
				walk(all[inc.Parent1])
			}
			if inc.Parent2 >= 0 && inc.Parent2 < len(all) {
				walk(all[inc.Parent2])
			}
		}
		if inc.Desc != "" {
			deriv = append(deriv, inc.Desc)
		}
	}
	walk(root)
	var pkgs []string
	pkgSet.ForEach(func(k string, _ bool) { pkgs = append(pkgs, k) })
	sortx.SortStable(pkgs, strings.Compare)
	return &ConflictProof{
		RootCausePackages: pkgs,
		Derivation:        deriv,
	}
}

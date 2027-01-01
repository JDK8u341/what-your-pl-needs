package pubgrubx

import (
	"errors"
	"strconv"
	"strings"
)

type preID struct {
	isNum bool
	num   uint64
	str   string
}

// SemVer represents a strict SemVer 2.0 version.
type SemVer struct {
	Major uint64
	Minor uint64
	Patch uint64
	Pre   []preID
	Build string
	Raw   string
}

// ParseSemVer parses a strict SemVer 2.0 string `MAJOR.MINOR.PATCH[-pre][+build]`.
func ParseSemVer(s string) (SemVer, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return SemVer{}, errors.New("pubgrubx: empty semver")
	}
	orig := s
	var build string
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		build = s[idx+1:]
		if build == "" {
			return SemVer{}, errors.New("pubgrubx: empty build metadata")
		}
		s = s[:idx]
	}
	var pre []preID
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		preStr := s[idx+1:]
		if preStr == "" {
			return SemVer{}, errors.New("pubgrubx: empty prerelease")
		}
		s = s[:idx]
		parts := strings.Split(preStr, ".")
		for _, p := range parts {
			if p == "" {
				return SemVer{}, errors.New("pubgrubx: empty prerelease identifier")
			}
			isDigits := true
			for i := 0; i < len(p); i++ {
				c := p[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-') {
					return SemVer{}, errors.New("pubgrubx: invalid prerelease char")
				}
				if c < '0' || c > '9' {
					isDigits = false
				}
			}
			if isDigits {
				if len(p) > 1 && p[0] == '0' {
					return SemVer{}, errors.New("pubgrubx: leading zero in numeric prerelease")
				}
				n, err := strconv.ParseUint(p, 10, 64)
				if err != nil {
					return SemVer{}, err
				}
				pre = append(pre, preID{isNum: true, num: n, str: p})
			} else {
				pre = append(pre, preID{isNum: false, str: p})
			}
		}
	}

	core := strings.Split(s, ".")
	if len(core) != 3 {
		return SemVer{}, errors.New("pubgrubx: semver requires MAJOR.MINOR.PATCH: " + orig)
	}
	var nums [3]uint64
	for i, part := range core {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return SemVer{}, errors.New("pubgrubx: invalid semver component in " + orig)
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return SemVer{}, errors.New("pubgrubx: non-digit in semver " + orig)
			}
		}
		v, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return SemVer{}, err
		}
		nums[i] = v
	}
	return SemVer{
		Major: nums[0],
		Minor: nums[1],
		Patch: nums[2],
		Pre:   pre,
		Build: build,
		Raw:   orig,
	}, nil
}

func (v SemVer) String() string {
	if v.Raw != "" {
		return v.Raw
	}
	s := strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
	if len(v.Pre) > 0 {
		ps := make([]string, len(v.Pre))
		for i, p := range v.Pre {
			ps[i] = p.str
		}
		s += "-" + strings.Join(ps, ".")
	}
	if v.Build != "" {
		s += "+" + v.Build
	}
	return s
}

// Compare compares two SemVer 2.0 versions (-1, 0, +1). Build metadata is ignored.
func (a SemVer) Compare(b SemVer) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	if len(a.Pre) == 0 && len(b.Pre) == 0 {
		return 0
	}
	if len(a.Pre) == 0 {
		return 1 // normal > prerelease
	}
	if len(b.Pre) == 0 {
		return -1
	}
	n := len(a.Pre)
	if len(b.Pre) < n {
		n = len(b.Pre)
	}
	for i := 0; i < n; i++ {
		pa, pb := a.Pre[i], b.Pre[i]
		if pa.isNum && pb.isNum {
			if pa.num != pb.num {
				if pa.num < pb.num {
					return -1
				}
				return 1
			}
		} else if pa.isNum != pb.isNum {
			if pa.isNum {
				return -1 // numeric < alphanumeric
			}
			return 1
		} else if pa.str != pb.str {
			if pa.str < pb.str {
				return -1
			}
			return 1
		}
	}
	if len(a.Pre) < len(b.Pre) {
		return -1
	}
	if len(a.Pre) > len(b.Pre) {
		return 1
	}
	return 0
}

// VersionRange represents a contiguous interval of SemVer versions.
type VersionRange struct {
	HasMin     bool
	Min        SemVer
	IncludeMin bool
	HasMax     bool
	Max        SemVer
	IncludeMax bool
}

func (r VersionRange) Contains(v SemVer) bool {
	if r.HasMin {
		c := v.Compare(r.Min)
		if c < 0 || (c == 0 && !r.IncludeMin) {
			return false
		}
	}
	if r.HasMax {
		c := v.Compare(r.Max)
		if c > 0 || (c == 0 && !r.IncludeMax) {
			return false
		}
	}
	return true
}

func (r VersionRange) String() string {
	if !r.HasMin && !r.HasMax {
		return "*"
	}
	if r.HasMin && r.HasMax && r.IncludeMin && r.IncludeMax && r.Min.Compare(r.Max) == 0 {
		return "=" + r.Min.String()
	}
	var sb strings.Builder
	if r.HasMin {
		if r.IncludeMin {
			sb.WriteString(">=")
		} else {
			sb.WriteByte('>')
		}
		sb.WriteString(r.Min.String())
	}
	if r.HasMax {
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		if r.IncludeMax {
			sb.WriteString("<=")
		} else {
			sb.WriteByte('<')
		}
		sb.WriteString(r.Max.String())
	}
	return sb.String()
}

// VersionSet is a normalized sorted disjoint union of VersionRanges.
type VersionSet struct {
	Ranges []VersionRange
}

func EmptySet() VersionSet { return VersionSet{} }
func AnySet() VersionSet   { return VersionSet{Ranges: []VersionRange{{}}} }
func ExactSet(v SemVer) VersionSet {
	return VersionSet{Ranges: []VersionRange{{HasMin: true, Min: v, IncludeMin: true, HasMax: true, Max: v, IncludeMax: true}}}
}

func (s VersionSet) IsEmpty() bool { return len(s.Ranges) == 0 }

func (s VersionSet) Contains(v SemVer) bool {
	for _, r := range s.Ranges {
		if r.Contains(v) {
			return true
		}
	}
	return false
}

func (s VersionSet) String() string {
	if len(s.Ranges) == 0 {
		return "∅"
	}
	parts := make([]string, len(s.Ranges))
	for i, r := range s.Ranges {
		parts[i] = r.String()
	}
	return strings.Join(parts, " || ")
}

func cmpMin(a, b VersionRange) int {
	if !a.HasMin && !b.HasMin {
		return 0
	}
	if !a.HasMin {
		return -1
	}
	if !b.HasMin {
		return 1
	}
	c := a.Min.Compare(b.Min)
	if c != 0 {
		return c
	}
	if a.IncludeMin == b.IncludeMin {
		return 0
	}
	if a.IncludeMin {
		return -1
	}
	return 1
}

func cmpMax(a, b VersionRange) int {
	if !a.HasMax && !b.HasMax {
		return 0
	}
	if !a.HasMax {
		return 1
	}
	if !b.HasMax {
		return -1
	}
	c := a.Max.Compare(b.Max)
	if c != 0 {
		return c
	}
	if a.IncludeMax == b.IncludeMax {
		return 0
	}
	if a.IncludeMax {
		return 1
	}
	return -1
}

func rangesOverlapOrTouch(a, b VersionRange) bool {
	if !a.HasMax || !b.HasMin {
		return true
	}
	c := a.Max.Compare(b.Min)
	if c > 0 {
		return true
	}
	if c < 0 {
		return false
	}
	return a.IncludeMax || b.IncludeMin
}

func intersectRange(a, b VersionRange) (VersionRange, bool) {
	out := a
	if cmpMin(b, out) > 0 {
		out.HasMin = b.HasMin
		out.Min = b.Min
		out.IncludeMin = b.IncludeMin
	}
	if cmpMax(b, out) < 0 {
		out.HasMax = b.HasMax
		out.Max = b.Max
		out.IncludeMax = b.IncludeMax
	}
	if out.HasMin && out.HasMax {
		c := out.Min.Compare(out.Max)
		if c > 0 || (c == 0 && (!out.IncludeMin || !out.IncludeMax)) {
			return VersionRange{}, false
		}
	}
	return out, true
}

func normalizeRanges(rs []VersionRange) VersionSet {
	if len(rs) == 0 {
		return EmptySet()
	}
	// Insertion sort by lower bound (usually very small slice)
	cp := make([]VersionRange, len(rs))
	copy(cp, rs)
	for i := 1; i < len(cp); i++ {
		cur := cp[i]
		j := i - 1
		for j >= 0 && cmpMin(cp[j], cur) > 0 {
			cp[j+1] = cp[j]
			j--
		}
		cp[j+1] = cur
	}
	var merged []VersionRange
	for _, r := range cp {
		if r.HasMin && r.HasMax {
			c := r.Min.Compare(r.Max)
			if c > 0 || (c == 0 && (!r.IncludeMin || !r.IncludeMax)) {
				continue
			}
		}
		if len(merged) == 0 {
			merged = append(merged, r)
			continue
		}
		last := &merged[len(merged)-1]
		if rangesOverlapOrTouch(*last, r) {
			if cmpMax(r, *last) > 0 {
				last.HasMax = r.HasMax
				last.Max = r.Max
				last.IncludeMax = r.IncludeMax
			}
		} else {
			merged = append(merged, r)
		}
	}
	return VersionSet{Ranges: merged}
}

func (a VersionSet) Union(b VersionSet) VersionSet {
	all := make([]VersionRange, 0, len(a.Ranges)+len(b.Ranges))
	all = append(all, a.Ranges...)
	all = append(all, b.Ranges...)
	return normalizeRanges(all)
}

func (a VersionSet) Intersect(b VersionSet) VersionSet {
	var out []VersionRange
	for _, ra := range a.Ranges {
		for _, rb := range b.Ranges {
			if ir, ok := intersectRange(ra, rb); ok {
				out = append(out, ir)
			}
		}
	}
	return normalizeRanges(out)
}

func (a VersionSet) Complement() VersionSet {
	if len(a.Ranges) == 0 {
		return AnySet()
	}
	var out []VersionRange
	curHasMin := false
	var curMin SemVer
	curIncMin := false

	for _, r := range a.Ranges {
		if r.HasMin {
			seg := VersionRange{
				HasMin:     curHasMin,
				Min:        curMin,
				IncludeMin: curIncMin,
				HasMax:     true,
				Max:        r.Min,
				IncludeMax: !r.IncludeMin,
			}
			if !seg.HasMin || seg.Min.Compare(seg.Max) < 0 || (seg.Min.Compare(seg.Max) == 0 && seg.IncludeMin && seg.IncludeMax) {
				out = append(out, seg)
			}
		}
		if !r.HasMax {
			return normalizeRanges(out)
		}
		curHasMin = true
		curMin = r.Max
		curIncMin = !r.IncludeMax
	}
	if curHasMin {
		out = append(out, VersionRange{HasMin: true, Min: curMin, IncludeMin: curIncMin})
	}
	return normalizeRanges(out)
}

func (a VersionSet) Difference(b VersionSet) VersionSet {
	return a.Intersect(b.Complement())
}

func (a VersionSet) SubsetOf(b VersionSet) bool {
	return a.Difference(b).IsEmpty()
}

func (a VersionSet) Disjoint(b VersionSet) bool {
	return a.Intersect(b).IsEmpty()
}

func (a VersionSet) Equal(b VersionSet) bool {
	return a.SubsetOf(b) && b.SubsetOf(a)
}

// ParseConstraint parses SemVer 2.0 range expressions (`^1.2.3`, `~1.2.3`, `>=1.0.0 <2.0.0`, `||`, `*`, `=`).
func ParseConstraint(expr string) (VersionSet, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" || expr == "*" {
		return AnySet(), nil
	}
	orParts := strings.Split(expr, "||")
	res := EmptySet()
	for _, orP := range orParts {
		orP = strings.TrimSpace(orP)
		if orP == "" {
			return EmptySet(), errors.New("pubgrubx: empty || clause in constraint: " + expr)
		}
		andSet, err := parseAndClause(orP)
		if err != nil {
			return EmptySet(), err
		}
		res = res.Union(andSet)
	}
	return res, nil
}

func parseAndClause(clause string) (VersionSet, error) {
	// Split on commas or spaces
	clause = strings.ReplaceAll(clause, ",", " ")
	fields := strings.Fields(clause)
	if len(fields) == 0 {
		return AnySet(), nil
	}
	// Rejoin bare comparator prefixes like ">= 1.0.0"
	var toks []string
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if (f == ">=" || f == "<=" || f == ">" || f == "<" || f == "=" || f == "^" || f == "~") && i+1 < len(fields) {
			toks = append(toks, f+fields[i+1])
			i++
		} else {
			toks = append(toks, f)
		}
	}

	cur := AnySet()
	for _, t := range toks {
		part, err := parseSingleComp(t)
		if err != nil {
			return EmptySet(), err
		}
		cur = cur.Intersect(part)
	}
	return cur, nil
}

func upperNoPre(maj, min, pat uint64) SemVer {
	// 0 prerelease identifier `X.Y.Z-0` is strictly less than every `X.Y.Z-*` prerelease
	// so `^1.2.3` (<2.0.0-0) never accidentally matches `2.0.0-alpha`!
	return SemVer{Major: maj, Minor: min, Patch: pat, Pre: []preID{{isNum: true, num: 0, str: "0"}}}
}

func parseSingleComp(t string) (VersionSet, error) {
	if t == "*" {
		return AnySet(), nil
	}
	switch {
	case strings.HasPrefix(t, "^"):
		v, err := ParseSemVer(t[1:])
		if err != nil {
			return EmptySet(), err
		}
		var hi SemVer
		if v.Major > 0 {
			hi = upperNoPre(v.Major+1, 0, 0)
		} else if v.Minor > 0 {
			hi = upperNoPre(0, v.Minor+1, 0)
		} else {
			hi = upperNoPre(0, 0, v.Patch+1)
		}
		return VersionSet{Ranges: []VersionRange{{HasMin: true, Min: v, IncludeMin: true, HasMax: true, Max: hi, IncludeMax: false}}}, nil

	case strings.HasPrefix(t, "~"):
		v, err := ParseSemVer(t[1:])
		if err != nil {
			return EmptySet(), err
		}
		hi := upperNoPre(v.Major, v.Minor+1, 0)
		return VersionSet{Ranges: []VersionRange{{HasMin: true, Min: v, IncludeMin: true, HasMax: true, Max: hi, IncludeMax: false}}}, nil

	case strings.HasPrefix(t, ">="):
		v, err := ParseSemVer(t[2:])
		if err != nil {
			return EmptySet(), err
		}
		return VersionSet{Ranges: []VersionRange{{HasMin: true, Min: v, IncludeMin: true}}}, nil

	case strings.HasPrefix(t, "<="):
		v, err := ParseSemVer(t[2:])
		if err != nil {
			return EmptySet(), err
		}
		return VersionSet{Ranges: []VersionRange{{HasMax: true, Max: v, IncludeMax: true}}}, nil

	case strings.HasPrefix(t, ">"):
		v, err := ParseSemVer(t[1:])
		if err != nil {
			return EmptySet(), err
		}
		return VersionSet{Ranges: []VersionRange{{HasMin: true, Min: v, IncludeMin: false}}}, nil

	case strings.HasPrefix(t, "<"):
		v, err := ParseSemVer(t[1:])
		if err != nil {
			return EmptySet(), err
		}
		return VersionSet{Ranges: []VersionRange{{HasMax: true, Max: v, IncludeMax: false}}}, nil

	case strings.HasPrefix(t, "="):
		v, err := ParseSemVer(t[1:])
		if err != nil {
			return EmptySet(), err
		}
		return ExactSet(v), nil

	default:
		v, err := ParseSemVer(t)
		if err != nil {
			return EmptySet(), err
		}
		return ExactSet(v), nil
	}
}

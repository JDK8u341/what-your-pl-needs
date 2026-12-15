package globx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type tokKind uint8

const (
	tokLiteral tokKind = iota
	tokAnyChar
	tokCharClass
	tokStar
)

type runeRange struct {
	lo uint32
	hi uint32
}

type segToken struct {
	kind    tokKind
	r       uint32
	negated bool
	ranges  []runeRange
}

type patSegment struct {
	doubleStar bool
	tokens     []segToken
}

// Glob is a compiled linear-time POSIX path glob matcher.
type Glob struct {
	leadingSlash bool
	segs         []patSegment
}

// CompileGlob compiles a POSIX glob pattern supporting *, ?, [...], [!...] / [^...], \, and **.
func CompileGlob(pattern string) (*Glob, error) {
	// Keep explicit DAG links to #07 pathurl and #12 clispec.
	_ = pathurl.URL{}
	_ = clispec.FlagSpec{}

	if len(pattern) == 0 {
		return &Glob{}, nil
	}

	raw := []byte(pattern)
	pos := 0
	leadingSlash := false
	if raw[0] == '/' {
		leadingSlash = true
		for pos < len(raw) && raw[pos] == '/' {
			pos++
		}
	}

	var segs []patSegment
	for pos < len(raw) {
		segStart := pos
		var tokens []segToken
		isRawDoubleStar := false

		// Scan one segment up to unescaped '/' outside [...].
		inSeg := true
		for pos < len(raw) && inSeg {
			c := raw[pos]
			if c == '/' {
				break
			}
			switch c {
			case '*':
				if len(tokens) == 0 || tokens[len(tokens)-1].kind != tokStar {
					tokens = append(tokens, segToken{kind: tokStar})
				}
				pos++
			case '?':
				tokens = append(tokens, segToken{kind: tokAnyChar})
				pos++
			case '\\':
				pos++
				if pos >= len(raw) {
					return nil, errors.New("globx: trailing backslash escape in pattern")
				}
				r, w, _ := utf8x.DecodeNext(raw[pos:])
				if w == 0 {
					return nil, errors.New("globx: trailing backslash escape in pattern")
				}
				tokens = append(tokens, segToken{kind: tokLiteral, r: r})
				pos += w
			case '[':
				tok, nextPos, err := parseCharClass(raw, pos)
				if err != nil {
					return nil, err
				}
				tokens = append(tokens, tok)
				pos = nextPos
			default:
				r, w, _ := utf8x.DecodeNext(raw[pos:])
				tokens = append(tokens, segToken{kind: tokLiteral, r: r})
				pos += w
			}
		}

		if pos-segStart == 2 && raw[segStart] == '*' && raw[segStart+1] == '*' {
			isRawDoubleStar = true
		}

		if isRawDoubleStar {
			// Collapse consecutive **/** to **.
			if len(segs) == 0 || !segs[len(segs)-1].doubleStar {
				segs = append(segs, patSegment{doubleStar: true})
			}
		} else if len(tokens) > 0 {
			segs = append(segs, patSegment{tokens: tokens})
		}

		for pos < len(raw) && raw[pos] == '/' {
			pos++
		}
	}

	return &Glob{
		leadingSlash: leadingSlash,
		segs:         segs,
	}, nil
}

func parseCharClass(raw []byte, start int) (segToken, int, error) {
	pos := start + 1 // skip '['
	if pos >= len(raw) {
		return segToken{}, 0, errors.New("globx: unclosed character class '['")
	}

	negated := false
	if raw[pos] == '!' || raw[pos] == '^' {
		negated = true
		pos++
	}
	if pos >= len(raw) {
		return segToken{}, 0, errors.New("globx: unclosed character class '['")
	}

	var ranges []runeRange
	first := true
	for pos < len(raw) {
		if raw[pos] == ']' && !first {
			return segToken{
				kind:    tokCharClass,
				negated: negated,
				ranges:  ranges,
			}, pos + 1, nil
		}
		first = false

		lo, nextPos, err := readClassRune(raw, pos)
		if err != nil {
			return segToken{}, 0, err
		}
		pos = nextPos

		if pos < len(raw) && raw[pos] == '-' && pos+1 < len(raw) && raw[pos+1] != ']' {
			pos++ // skip '-'
			hi, nextPos2, err := readClassRune(raw, pos)
			if err != nil {
				return segToken{}, 0, err
			}
			if hi < lo {
				return segToken{}, 0, errors.New("globx: reversed range in character class")
			}
			ranges = append(ranges, runeRange{lo: lo, hi: hi})
			pos = nextPos2
		} else {
			ranges = append(ranges, runeRange{lo: lo, hi: lo})
		}
	}
	return segToken{}, 0, errors.New("globx: unclosed character class '['")
}

func readClassRune(raw []byte, pos int) (uint32, int, error) {
	if pos >= len(raw) {
		return 0, 0, errors.New("globx: unclosed character class '['")
	}
	if raw[pos] == '\\' {
		pos++
		if pos >= len(raw) {
			return 0, 0, errors.New("globx: trailing backslash inside character class")
		}
	}
	r, w, _ := utf8x.DecodeNext(raw[pos:])
	if w == 0 {
		return 0, 0, errors.New("globx: unexpected end of pattern")
	}
	return r, pos + w, nil
}

func matchOneRune(tok segToken, r uint32) bool {
	switch tok.kind {
	case tokLiteral:
		return r == tok.r
	case tokAnyChar:
		return true
	case tokCharClass:
		inSet := false
		for _, rg := range tok.ranges {
			if r >= rg.lo && r <= rg.hi {
				inSet = true
				break
			}
		}
		if tok.negated {
			return !inSet
		}
		return inSet
	default:
		return false
	}
}

func decodeRunes(s string) []uint32 {
	b := []byte(s)
	out := make([]uint32, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] <= 0x7F {
			out = append(out, uint32(b[i]))
			i++
			continue
		}
		r, w, _ := utf8x.DecodeNext(b[i:])
		out = append(out, r)
		i += w
	}
	return out
}

// matchSegment implements the O(|pat| * |seg|) non-backtracking two-pointer wildcard matcher.
func matchSegment(tokens []segToken, seg []uint32) bool {
	pi, si := 0, 0
	starP, starS := -1, -1

	for si < len(seg) {
		if pi < len(tokens) && tokens[pi].kind == tokStar {
			starP = pi
			starS = si
			pi++
		} else if pi < len(tokens) && matchOneRune(tokens[pi], seg[si]) {
			pi++
			si++
		} else if starP >= 0 {
			starS++
			si = starS
			pi = starP + 1
		} else {
			return false
		}
	}
	for pi < len(tokens) && tokens[pi].kind == tokStar {
		pi++
	}
	return pi == len(tokens)
}

func splitPosixSegments(p string) ([]string, bool) {
	if len(p) == 0 {
		return nil, false
	}
	leadingSlash := p[0] == '/'
	var segs []string
	i := 0
	n := len(p)
	for i < n {
		for i < n && p[i] == '/' {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && p[i] != '/' {
			i++
		}
		segs = append(segs, p[start:i])
	}
	return segs, leadingSlash
}

// Match tests whether posixPath matches the compiled glob in guaranteed polynomial/linear time.
func (g *Glob) Match(posixPath string) bool {
	if len(posixPath) == 0 {
		return len(g.segs) == 0 && !g.leadingSlash
	}
	pathSegs, pathLeading := splitPosixSegments(posixPath)
	if g.leadingSlash != pathLeading {
		return false
	}
	if len(g.segs) == 0 {
		return len(pathSegs) == 0
	}
	return matchPathSegments(g.segs, pathSegs)
}

func matchPathSegments(patSegs []patSegment, pathSegs []string) bool {
	m := len(patSegs)
	n := len(pathSegs)

	// Lazily decode path segment runes on demand.
	runeSegs := make([][]uint32, n)
	getRunes := func(idx int) []uint32 {
		if runeSegs[idx] == nil {
			runeSegs[idx] = decodeRunes(pathSegs[idx])
		}
		return runeSegs[idx]
	}

	dp := make([]bool, n+1)
	next := make([]bool, n+1)
	dp[0] = true

	for i := 0; i < m; i++ {
		for j := 0; j <= n; j++ {
			next[j] = false
		}
		if patSegs[i].doubleStar {
			seenTrue := false
			if i == m-1 {
				// Trailing ** (including standalone ** or foo/**) requires 1+ nested segments.
				for j := 0; j <= n; j++ {
					next[j] = seenTrue
					if dp[j] {
						seenTrue = true
					}
				}
			} else {
				// Non-trailing ** (**/foo or a/**/b) matches 0 or more segments.
				for j := 0; j <= n; j++ {
					if dp[j] {
						seenTrue = true
					}
					next[j] = seenTrue
				}
			}
		} else {
			for j := 0; j < n; j++ {
				if dp[j] && matchSegment(patSegs[i].tokens, getRunes(j)) {
					next[j+1] = true
				}
			}
		}
		dp, next = next, dp
	}
	return dp[n]
}

// IgnoreRule represents one compiled Git .gitignore rule.
type IgnoreRule struct {
	negated bool
	dirOnly bool
	glob    *Glob
}

// IgnoreSet is an ordered list of compiled Git .gitignore rules.
type IgnoreSet struct {
	rules []IgnoreRule
}

// stripUnescapedTrailingSpaces strips trailing ASCII ' ' characters unless escaped by an odd number of '\'.
func stripUnescapedTrailingSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' {
		bs := 0
		for j := end - 2; j >= 0 && s[j] == '\\'; j-- {
			bs++
		}
		if (bs & 1) == 1 {
			break
		}
		end--
	}
	return s[:end]
}

// CompileGitignore compiles ordered .gitignore lines into an IgnoreSet.
func CompileGitignore(lines []string) (*IgnoreSet, error) {
	set := &IgnoreSet{}
	for _, rawLine := range lines {
		line := rawLine
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(line) == 0 {
			continue
		}
		// Unescaped '#' starts a comment line.
		if line[0] == '#' {
			continue
		}
		line = stripUnescapedTrailingSpaces(line)
		if len(line) == 0 {
			continue
		}

		negated := false
		if line[0] == '!' {
			negated = true
			line = line[1:]
		}
		if len(line) == 0 {
			continue
		}

		dirOnly := false
		if line[len(line)-1] == '/' {
			dirOnly = true
			line = line[:len(line)-1]
		}
		if len(line) == 0 {
			continue
		}

		// Anchoring: if remaining pattern contains '/' anywhere, it is anchored to repo root.
		hasSlash := coreio.IndexByteString(line, '/') >= 0
		var patStr string
		if hasSlash {
			if line[0] == '/' {
				line = line[1:]
			}
			if len(line) == 0 {
				continue
			}
			patStr = line
		} else {
			patStr = "**/" + line
		}

		g, err := CompileGlob(patStr)
		if err != nil {
			return nil, err
		}
		set.rules = append(set.rules, IgnoreRule{
			negated: negated,
			dirOnly: dirOnly,
			glob:    g,
		})
	}
	return set, nil
}

func (s *IgnoreSet) evalSingleSegs(pathSegs []string, isDir bool) bool {
	ignored := false
	for _, r := range s.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if matchPathSegments(r.glob.segs, pathSegs) {
			ignored = !r.negated
		}
	}
	return ignored
}

// IsIgnored evaluates posixPath against the ordered .gitignore rules, enforcing the
// parent-directory-ignored invariant (if any ancestor dir is ignored, descendants stay ignored).
func (s *IgnoreSet) IsIgnored(posixPath string, isDir bool) bool {
	p := posixPath
	if len(p) > 0 && p[len(p)-1] == '/' {
		isDir = true
		for len(p) > 0 && p[len(p)-1] == '/' {
			p = p[:len(p)-1]
		}
	}
	for len(p) >= 2 && p[0] == '.' && p[1] == '/' {
		p = p[2:]
	}
	pathSegs, _ := splitPosixSegments(p)
	if len(pathSegs) == 0 {
		return false
	}

	// Evaluate every ancestor directory prefix first: if any ancestor is ignored, stop immediately.
	for k := 1; k < len(pathSegs); k++ {
		if s.evalSingleSegs(pathSegs[:k], true) {
			return true
		}
	}
	return s.evalSingleSegs(pathSegs, isDir)
}

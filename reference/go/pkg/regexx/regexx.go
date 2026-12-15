package regexx

import (
	"bytes"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const (
	maxQuantifierRepeat = 1000
	maxParseDepth       = 128
	maxProgInsts        = 50000
)

// SyntaxError represents a regex compilation error with exact byte span for #19 diagx.
type SyntaxError struct {
	Pattern string
	Start   int
	End     int
	Message string
}

func (e *SyntaxError) Error() string {
	return "regexx: " + e.Message + " at byte " + coreio.FormatUintDecimal(uint64(e.Start))
}

// RenderDiag renders this SyntaxError using #19 diagx plain source-span formatting.
func (e *SyntaxError) RenderDiag() string {
	pat := e.Pattern
	if !utf8x.Validate([]byte(pat)) {
		return e.Error() + "\n"
	}
	sf, err := diagx.NewSourceFile("<pattern>", []byte(pat))
	if err != nil {
		return e.Error() + "\n"
	}
	st := e.Start
	en := e.End
	if st < 0 {
		st = 0
	}
	if st > len(pat) {
		st = len(pat)
	}
	if en < st {
		en = st
	}
	if en > len(pat) {
		en = len(pat)
	}
	if en == st && st < len(pat) {
		_, w, _ := utf8x.DecodeNext([]byte(pat[st:]))
		if w > 0 && st+w <= len(pat) {
			en = st + w
		}
	}
	bundle := &diagx.DiagnosticBundle{
		File: "<pattern>",
		Diagnostics: []diagx.Diagnostic{
			{
				Severity: "error",
				Code:     "RE001",
				Message:  e.Message,
				Spans: []diagx.Span{
					{
						Start:   st,
						End:     en,
						Label:   e.Message,
						Primary: true,
					},
				},
			},
		},
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	if err := diagx.RenderText(sf, bundle, diagx.TextOptions{Color: false, TabWidth: 4}, bw); err != nil {
		return e.Error() + "\n"
	}
	return buf.String()
}

type runeRange struct {
	lo uint32
	hi uint32
}

type instOp uint8

const (
	opChar instOp = iota
	opAnyNotNL
	opAnyChar
	opClass
	opAnchorStart
	opAnchorEnd
	opJmp
	opSplit
	opSave
	opMatch
)

type inst struct {
	op      instOp
	r       uint32
	x       int
	y       int
	slot    int
	negated bool
	ranges  []runeRange
}

// Regex is a compiled linear-time Thompson NFA / PikeVM regular expression.
type Regex struct {
	pattern         string
	caseInsensitive bool
	numGroups       int // total capturing groups (excluding group 0)
	numSlots        int // 2 * (numGroups + 1)
	prog            []inst
	anchoredStart   int
}

// Match represents a single leftmost-first match with byte offsets and capture group spans.
// Groups has length numGroups+1; Groups[g] = [start, end] byte offsets, or [-1, -1] if unmatched.
type Match struct {
	Start  int
	End    int
	Groups [][2]int
}

// --- AST & Recursive-Descent Parser ---

type astKind uint8

const (
	astEmpty astKind = iota
	astChar
	astAnyNotNL
	astClass
	astAnchorStart
	astAnchorEnd
	astConcat
	astAlt
	astCapture
	astRepeat
)

type astNode struct {
	kind      astKind
	r         uint32
	negated   bool
	ranges    []runeRange
	groupIdx  int
	minRep    int
	maxRep    int
	unbounded bool
	lazy      bool
	children  []*astNode
	child     *astNode
}

type parser struct {
	pat             string
	pos             int
	depth           int
	numGroups       int
	caseInsensitive bool
}

func (p *parser) syntaxErr(start, end int, msg string) *SyntaxError {
	return &SyntaxError{
		Pattern: p.pat,
		Start:   start,
		End:     end,
		Message: msg,
	}
}

func asciiToLower(r uint32) uint32 {
	if r >= 'A' && r <= 'Z' {
		return r + 32
	}
	return r
}

func asciiToUpper(r uint32) uint32 {
	if r >= 'a' && r <= 'z' {
		return r - 32
	}
	return r
}

func foldCaseRanges(ranges []runeRange) []runeRange {
	out := make([]runeRange, 0, len(ranges)*2)
	for _, rg := range ranges {
		out = append(out, rg)
		// Overlap with 'A'..'Z'
		loU := rg.lo
		if loU < 'A' {
			loU = 'A'
		}
		hiU := rg.hi
		if hiU > 'Z' {
			hiU = 'Z'
		}
		if loU <= hiU {
			out = append(out, runeRange{lo: loU + 32, hi: hiU + 32})
		}
		// Overlap with 'a'..'z'
		loL := rg.lo
		if loL < 'a' {
			loL = 'a'
		}
		hiL := rg.hi
		if hiL > 'z' {
			hiL = 'z'
		}
		if loL <= hiL {
			out = append(out, runeRange{lo: loL - 32, hi: hiL - 32})
		}
	}
	return out
}

func shorthandRanges(ch byte) ([]runeRange, bool) {
	switch ch {
	case 'd':
		return []runeRange{{'0', '9'}}, true
	case 'D':
		return []runeRange{{0, '0' - 1}, {'9' + 1, utf8x.MaxRune}}, true
	case 'w':
		return []runeRange{{'0', '9'}, {'A', 'Z'}, {'_', '_'}, {'a', 'z'}}, true
	case 'W':
		return []runeRange{
			{0, '0' - 1},
			{'9' + 1, 'A' - 1},
			{'Z' + 1, '_' - 1},
			{'_' + 1, 'a' - 1},
			{'z' + 1, utf8x.MaxRune},
		}, true
	case 's':
		return []runeRange{{'\t', '\r'}, {' ', ' '}}, true
	case 'S':
		return []runeRange{{0, '\t' - 1}, {'\r' + 1, ' ' - 1}, {' ' + 1, utf8x.MaxRune}}, true
	default:
		return nil, false
	}
}

func (p *parser) parseAlt() (*astNode, error) {
	first, err := p.parseConcat()
	if err != nil {
		return nil, err
	}
	branches := []*astNode{first}
	for p.pos < len(p.pat) && p.pat[p.pos] == '|' {
		p.pos++
		next, err := p.parseConcat()
		if err != nil {
			return nil, err
		}
		branches = append(branches, next)
	}
	if len(branches) == 1 {
		return first, nil
	}
	return &astNode{kind: astAlt, children: branches}, nil
}

func (p *parser) parseConcat() (*astNode, error) {
	var items []*astNode
	for p.pos < len(p.pat) {
		c := p.pat[p.pos]
		if c == '|' || c == ')' {
			break
		}
		item, err := p.parseQuantified()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return &astNode{kind: astEmpty}, nil
	}
	if len(items) == 1 {
		return items[0], nil
	}
	return &astNode{kind: astConcat, children: items}, nil
}

func isQuantifierStart(c byte) bool {
	return c == '*' || c == '+' || c == '?' || c == '{'
}

func (p *parser) parseQuantified() (*astNode, error) {
	atomStart := p.pos
	if isQuantifierStart(p.pat[p.pos]) {
		return nil, p.syntaxErr(atomStart, atomStart+1, "quantifier has nothing to repeat")
	}
	atom, err := p.parseAtom()
	if err != nil {
		return nil, err
	}
	if p.pos >= len(p.pat) || !isQuantifierStart(p.pat[p.pos]) {
		return atom, nil
	}

	qStart := p.pos
	var minRep, maxRep int
	unbounded := false
	switch p.pat[p.pos] {
	case '*':
		minRep = 0
		unbounded = true
		p.pos++
	case '+':
		minRep = 1
		unbounded = true
		p.pos++
	case '?':
		minRep = 0
		maxRep = 1
		p.pos++
	case '{':
		m, n, unb, err := p.parseBraceQuantifier()
		if err != nil {
			return nil, err
		}
		minRep = m
		maxRep = n
		unbounded = unb
	}

	lazy := false
	if p.pos < len(p.pat) && p.pat[p.pos] == '?' {
		lazy = true
		p.pos++
	}
	// Reject chained ungrouped quantifiers like a** or a+?+
	if p.pos < len(p.pat) && isQuantifierStart(p.pat[p.pos]) {
		return nil, p.syntaxErr(qStart, p.pos+1, "unexpected nested quantifier")
	}
	if atom.kind == astAnchorStart || atom.kind == astAnchorEnd {
		return nil, p.syntaxErr(qStart, p.pos, "cannot apply quantifier to anchor")
	}
	return &astNode{
		kind:      astRepeat,
		minRep:    minRep,
		maxRep:    maxRep,
		unbounded: unbounded,
		lazy:      lazy,
		child:     atom,
	}, nil
}

func (p *parser) parseBraceQuantifier() (minRep int, maxRep int, unbounded bool, err error) {
	start := p.pos
	p.pos++ // skip '{'
	if p.pos >= len(p.pat) {
		return 0, 0, false, p.syntaxErr(start, p.pos, "unclosed repetition quantifier '{'")
	}
	mStart := p.pos
	for p.pos < len(p.pat) && p.pat[p.pos] >= '0' && p.pat[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == mStart {
		return 0, 0, false, p.syntaxErr(start, p.pos+1, "expected integer in repetition quantifier")
	}
	mv, ok := coreio.ParseUint64(p.pat[mStart:p.pos])
	if !ok || mv > maxQuantifierRepeat {
		return 0, 0, false, p.syntaxErr(start, p.pos, "repetition count exceeds maximum 1000")
	}
	minRep = int(mv)

	if p.pos >= len(p.pat) {
		return 0, 0, false, p.syntaxErr(start, p.pos, "unclosed repetition quantifier '{'")
	}
	if p.pat[p.pos] == '}' {
		p.pos++
		return minRep, minRep, false, nil
	}
	if p.pat[p.pos] != ',' {
		return 0, 0, false, p.syntaxErr(start, p.pos+1, "expected ',' or '}' in repetition quantifier")
	}
	p.pos++ // skip ','
	if p.pos >= len(p.pat) {
		return 0, 0, false, p.syntaxErr(start, p.pos, "unclosed repetition quantifier '{'")
	}
	if p.pat[p.pos] == '}' {
		p.pos++
		return minRep, 0, true, nil
	}

	nStart := p.pos
	for p.pos < len(p.pat) && p.pat[p.pos] >= '0' && p.pat[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == nStart || p.pos >= len(p.pat) || p.pat[p.pos] != '}' {
		end := p.pos
		if end < len(p.pat) {
			end++
		}
		return 0, 0, false, p.syntaxErr(start, end, "invalid upper bound in repetition quantifier")
	}
	nv, ok := coreio.ParseUint64(p.pat[nStart:p.pos])
	p.pos++ // skip '}'
	if !ok || nv > maxQuantifierRepeat {
		return 0, 0, false, p.syntaxErr(start, p.pos, "repetition count exceeds maximum 1000")
	}
	maxRep = int(nv)
	if maxRep < minRep {
		return 0, 0, false, p.syntaxErr(start, p.pos, "invalid repetition range: max < min")
	}
	return minRep, maxRep, false, nil
}

func (p *parser) parseAtom() (*astNode, error) {
	c := p.pat[p.pos]
	switch c {
	case '(':
		openPos := p.pos
		p.depth++
		if p.depth > maxParseDepth {
			return nil, p.syntaxErr(openPos, openPos+1, "regex group nesting exceeds maximum depth")
		}
		p.pos++
		capturing := true
		groupIdx := 0
		if p.pos+1 < len(p.pat) && p.pat[p.pos] == '?' {
			if p.pat[p.pos+1] == ':' {
				capturing = false
				p.pos += 2
			} else {
				return nil, p.syntaxErr(openPos, p.pos+2, "unsupported group syntax '(?'")
			}
		} else if p.pos < len(p.pat) && p.pat[p.pos] == '?' {
			return nil, p.syntaxErr(openPos, p.pos+1, "unsupported group syntax '(?'")
		}
		if capturing {
			p.numGroups++
			groupIdx = p.numGroups
		}
		inner, err := p.parseAlt()
		if err != nil {
			return nil, err
		}
		if p.pos >= len(p.pat) || p.pat[p.pos] != ')' {
			return nil, p.syntaxErr(openPos, len(p.pat), "unclosed group '('")
		}
		p.pos++
		p.depth--
		if capturing {
			return &astNode{kind: astCapture, groupIdx: groupIdx, child: inner}, nil
		}
		return inner, nil

	case '[':
		return p.parseCharClass()

	case '.':
		p.pos++
		return &astNode{kind: astAnyNotNL}, nil

	case '^':
		p.pos++
		return &astNode{kind: astAnchorStart}, nil

	case '$':
		p.pos++
		return &astNode{kind: astAnchorEnd}, nil

	case '\\':
		return p.parseEscapeAtom()

	default:
		r, w, _ := utf8x.DecodeNext([]byte(p.pat[p.pos:]))
		p.pos += w
		return p.makeLiteralNode(r), nil
	}
}

func (p *parser) makeLiteralNode(r uint32) *astNode {
	if p.caseInsensitive && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
		return &astNode{
			kind:    astClass,
			negated: false,
			ranges:  []runeRange{{asciiToUpper(r), asciiToUpper(r)}, {asciiToLower(r), asciiToLower(r)}},
		}
	}
	return &astNode{kind: astChar, r: r}
}

func (p *parser) parseEscapeAtom() (*astNode, error) {
	escStart := p.pos
	p.pos++ // skip '\'
	if p.pos >= len(p.pat) {
		return nil, p.syntaxErr(escStart, p.pos, "trailing backslash escape")
	}
	c := p.pat[p.pos]
	if rgs, ok := shorthandRanges(c); ok {
		p.pos++
		return &astNode{kind: astClass, negated: false, ranges: rgs}, nil
	}
	switch c {
	case 'n':
		p.pos++
		return &astNode{kind: astChar, r: '\n'}, nil
	case 'r':
		p.pos++
		return &astNode{kind: astChar, r: '\r'}, nil
	case 't':
		p.pos++
		return &astNode{kind: astChar, r: '\t'}, nil
	case 'f':
		p.pos++
		return &astNode{kind: astChar, r: '\f'}, nil
	case 'v':
		p.pos++
		return &astNode{kind: astChar, r: '\v'}, nil
	default:
		r, w, _ := utf8x.DecodeNext([]byte(p.pat[p.pos:]))
		p.pos += w
		return p.makeLiteralNode(r), nil
	}
}

func (p *parser) parseCharClass() (*astNode, error) {
	openPos := p.pos
	p.pos++ // skip '['
	if p.pos >= len(p.pat) {
		return nil, p.syntaxErr(openPos, p.pos, "unclosed character class '['")
	}
	negated := false
	if p.pat[p.pos] == '^' {
		negated = true
		p.pos++
	}
	if p.pos >= len(p.pat) {
		return nil, p.syntaxErr(openPos, p.pos, "unclosed character class '['")
	}

	var ranges []runeRange
	first := true
	for p.pos < len(p.pat) {
		if p.pat[p.pos] == ']' && !first {
			p.pos++
			if p.caseInsensitive {
				ranges = foldCaseRanges(ranges)
			}
			return &astNode{kind: astClass, negated: negated, ranges: ranges}, nil
		}
		first = false

		itemStart := p.pos
		lo, shRanges, isShorthand, err := p.readClassAtom()
		if err != nil {
			return nil, err
		}
		if isShorthand {
			ranges = append(ranges, shRanges...)
			continue
		}

		if p.pos < len(p.pat) && p.pat[p.pos] == '-' && p.pos+1 < len(p.pat) && p.pat[p.pos+1] != ']' {
			p.pos++ // skip '-'
			hi, _, hiShorthand, err := p.readClassAtom()
			if err != nil {
				return nil, err
			}
			if hiShorthand {
				return nil, p.syntaxErr(itemStart, p.pos, "cannot use character class shorthand in range")
			}
			if hi < lo {
				return nil, p.syntaxErr(itemStart, p.pos, "reversed character class range")
			}
			ranges = append(ranges, runeRange{lo: lo, hi: hi})
		} else {
			ranges = append(ranges, runeRange{lo: lo, hi: lo})
		}
	}
	return nil, p.syntaxErr(openPos, len(p.pat), "unclosed character class '['")
}

func (p *parser) readClassAtom() (r uint32, sh []runeRange, isShorthand bool, err error) {
	if p.pat[p.pos] == '\\' {
		escPos := p.pos
		p.pos++
		if p.pos >= len(p.pat) {
			return 0, nil, false, p.syntaxErr(escPos, p.pos, "trailing backslash inside character class")
		}
		c := p.pat[p.pos]
		if rgs, ok := shorthandRanges(c); ok {
			p.pos++
			return 0, rgs, true, nil
		}
		switch c {
		case 'n':
			p.pos++
			return '\n', nil, false, nil
		case 'r':
			p.pos++
			return '\r', nil, false, nil
		case 't':
			p.pos++
			return '\t', nil, false, nil
		case 'f':
			p.pos++
			return '\f', nil, false, nil
		case 'v':
			p.pos++
			return '\v', nil, false, nil
		default:
			rn, w, _ := utf8x.DecodeNext([]byte(p.pat[p.pos:]))
			p.pos += w
			return rn, nil, false, nil
		}
	}
	rn, w, _ := utf8x.DecodeNext([]byte(p.pat[p.pos:]))
	p.pos += w
	return rn, nil, false, nil
}

// --- NFA Bytecode Compiler ---

type compiler struct {
	pat  string
	prog []inst
}

func (c *compiler) emit(in inst) (int, error) {
	if len(c.prog) >= maxProgInsts {
		return 0, &SyntaxError{
			Pattern: c.pat,
			Start:   0,
			End:     len(c.pat),
			Message: "compiled regex exceeds maximum instruction budget",
		}
	}
	pc := len(c.prog)
	c.prog = append(c.prog, in)
	return pc, nil
}

func (c *compiler) compileNode(n *astNode) error {
	switch n.kind {
	case astEmpty:
		return nil
	case astChar:
		_, err := c.emit(inst{op: opChar, r: n.r})
		return err
	case astAnyNotNL:
		_, err := c.emit(inst{op: opAnyNotNL})
		return err
	case astClass:
		_, err := c.emit(inst{op: opClass, negated: n.negated, ranges: n.ranges})
		return err
	case astAnchorStart:
		_, err := c.emit(inst{op: opAnchorStart})
		return err
	case astAnchorEnd:
		_, err := c.emit(inst{op: opAnchorEnd})
		return err
	case astConcat:
		for _, ch := range n.children {
			if err := c.compileNode(ch); err != nil {
				return err
			}
		}
		return nil
	case astCapture:
		if _, err := c.emit(inst{op: opSave, slot: 2 * n.groupIdx}); err != nil {
			return err
		}
		if err := c.compileNode(n.child); err != nil {
			return err
		}
		_, err := c.emit(inst{op: opSave, slot: 2*n.groupIdx + 1})
		return err
	case astAlt:
		// Chain splits cleanly: Split(b0, next); b0; Jmp(end); ...
		var endJmps []int
		for i, ch := range n.children {
			if i < len(n.children)-1 {
				splitPC, err := c.emit(inst{op: opSplit})
				if err != nil {
					return err
				}
				c.prog[splitPC].x = len(c.prog)
				if err := c.compileNode(ch); err != nil {
					return err
				}
				jmpPC, err := c.emit(inst{op: opJmp})
				if err != nil {
					return err
				}
				endJmps = append(endJmps, jmpPC)
				c.prog[splitPC].y = len(c.prog)
			} else {
				if err := c.compileNode(ch); err != nil {
					return err
				}
			}
		}
		endPC := len(c.prog)
		for _, jpc := range endJmps {
			c.prog[jpc].x = endPC
		}
		return nil
	case astRepeat:
		// Emit minRep mandatory copies
		for i := 0; i < n.minRep; i++ {
			if err := c.compileNode(n.child); err != nil {
				return err
			}
		}
		if n.unbounded {
			// Emit e* or e*?
			splitPC, err := c.emit(inst{op: opSplit})
			if err != nil {
				return err
			}
			bodyPC := len(c.prog)
			if err := c.compileNode(n.child); err != nil {
				return err
			}
			if _, err := c.emit(inst{op: opJmp, x: splitPC}); err != nil {
				return err
			}
			afterPC := len(c.prog)
			if n.lazy {
				c.prog[splitPC].x = afterPC
				c.prog[splitPC].y = bodyPC
			} else {
				c.prog[splitPC].x = bodyPC
				c.prog[splitPC].y = afterPC
			}
			return nil
		}
		// Emit (maxRep - minRep) optional copies
		for i := n.minRep; i < n.maxRep; i++ {
			splitPC, err := c.emit(inst{op: opSplit})
			if err != nil {
				return err
			}
			bodyPC := len(c.prog)
			if err := c.compileNode(n.child); err != nil {
				return err
			}
			afterPC := len(c.prog)
			if n.lazy {
				c.prog[splitPC].x = afterPC
				c.prog[splitPC].y = bodyPC
			} else {
				c.prog[splitPC].x = bodyPC
				c.prog[splitPC].y = afterPC
			}
		}
		return nil
	}
	return nil
}

// Compile parses and compiles pattern into a linear-time Thompson NFA / PikeVM Regex.
func Compile(pattern string, caseInsensitive bool) (*Regex, error) {
	// Keep explicit DAG links to #11 jsonx and #12 clispec.
	_ = jsonx.KindNull
	_ = clispec.FlagSpec{}

	p := &parser{
		pat:             pattern,
		caseInsensitive: caseInsensitive,
	}
	root, err := p.parseAlt()
	if err != nil {
		return nil, err
	}
	if p.pos < len(pattern) {
		return nil, p.syntaxErr(p.pos, p.pos+1, "unexpected closing ')'")
	}

	c := &compiler{pat: pattern}
	// Unanchored leftmost-first prefix:
	// 0: Split(3, 1)   // try matching at current pos FIRST, else advance 1 char
	// 1: AnyChar
	// 2: Jmp(0)
	// 3: Save(0)       // anchoredStart
	_, _ = c.emit(inst{op: opSplit, x: 3, y: 1})
	_, _ = c.emit(inst{op: opAnyChar})
	_, _ = c.emit(inst{op: opJmp, x: 0})
	anchoredStart, _ := c.emit(inst{op: opSave, slot: 0})
	if err := c.compileNode(root); err != nil {
		return nil, err
	}
	if _, err := c.emit(inst{op: opSave, slot: 1}); err != nil {
		return nil, err
	}
	if _, err := c.emit(inst{op: opMatch}); err != nil {
		return nil, err
	}

	return &Regex{
		pattern:         pattern,
		caseInsensitive: caseInsensitive,
		numGroups:       p.numGroups,
		numSlots:        2 * (p.numGroups + 1),
		prog:            c.prog,
		anchoredStart:   anchoredStart,
	}, nil
}

// NumGroups returns the number of explicit capturing groups (excluding group 0).
func (re *Regex) NumGroups() int {
	return re.numGroups
}

func matchesClass(r uint32, ranges []runeRange, negated bool) bool {
	inSet := false
	for _, rg := range ranges {
		if r >= rg.lo && r <= rg.hi {
			inSet = true
			break
		}
	}
	if negated {
		return !inSet
	}
	return inSet
}

// --- Fast Zero-Alloc Thompson NFA Matcher (for Match / grep) ---

// Matcher holds reusable scratch buffers for zero-allocation streaming Match calls.
type Matcher struct {
	re       *Regex
	genStamp []int
	curGen   int
	clist    []int
	nlist    []int
	stack    []int
}

// NewMatcher allocates reusable NFA scratch buffers bound to re.
func (re *Regex) NewMatcher() *Matcher {
	n := len(re.prog)
	return &Matcher{
		re:       re,
		genStamp: make([]int, n),
		clist:    make([]int, 0, n),
		nlist:    make([]int, 0, n),
		stack:    make([]int, 0, n),
	}
}

func (m *Matcher) nextGen() int {
	m.curGen++
	if m.curGen == 0 {
		for i := range m.genStamp {
			m.genStamp[i] = 0
		}
		m.curGen = 1
	}
	return m.curGen
}

func (m *Matcher) addPCs(dst *[]int, startPC int, pos int, textLen int, gen int) bool {
	prog := m.re.prog
	matched := false
	m.stack = append(m.stack[:0], startPC)
	for len(m.stack) > 0 {
		pc := m.stack[len(m.stack)-1]
		m.stack = m.stack[:len(m.stack)-1]
		if m.genStamp[pc] == gen {
			continue
		}
		m.genStamp[pc] = gen
		in := prog[pc]
		switch in.op {
		case opJmp:
			m.stack = append(m.stack, in.x)
		case opSplit:
			m.stack = append(m.stack, in.y)
			m.stack = append(m.stack, in.x)
		case opSave:
			m.stack = append(m.stack, pc+1)
		case opAnchorStart:
			if pos == 0 {
				m.stack = append(m.stack, pc+1)
			}
		case opAnchorEnd:
			if pos == textLen {
				m.stack = append(m.stack, pc+1)
			}
		case opMatch:
			matched = true
		default:
			*dst = append(*dst, pc)
		}
	}
	return matched
}

// Match reports whether text contains any match of the compiled regex (O(m * n) guaranteed).
func (m *Matcher) Match(text []byte) bool {
	prog := m.re.prog
	textLen := len(text)
	m.clist = m.clist[:0]
	if m.addPCs(&m.clist, 0, 0, textLen, m.nextGen()) {
		return true
	}

	pos := 0
	for pos < textLen && len(m.clist) > 0 {
		var r uint32
		var width int
		if text[pos] <= 0x7F {
			r = uint32(text[pos])
			width = 1
		} else {
			r, width, _ = utf8x.DecodeNext(text[pos:])
		}
		nextPos := pos + width
		gen := m.nextGen()
		m.nlist = m.nlist[:0]
		for _, pc := range m.clist {
			in := prog[pc]
			matched := false
			switch in.op {
			case opChar:
				matched = r == in.r
			case opAnyNotNL:
				matched = r != '\n'
			case opAnyChar:
				matched = true
			case opClass:
				matched = matchesClass(r, in.ranges, in.negated)
			}
			if matched {
				if m.addPCs(&m.nlist, pc+1, nextPos, textLen, gen) {
					return true
				}
			}
		}
		m.clist, m.nlist = m.nlist, m.clist
		pos = nextPos
	}
	return false
}

// Match reports whether text contains any match of re.
func (re *Regex) Match(text []byte) bool {
	return re.NewMatcher().Match(text)
}

// MatchFull reports whether the ENTIRE text matches re (anchored ^...$).
func (re *Regex) MatchFull(text []byte) bool {
	m := re.NewMatcher()
	prog := re.prog
	textLen := len(text)
	m.clist = m.clist[:0]
	if m.addPCs(&m.clist, re.anchoredStart, 0, textLen, m.nextGen()) && textLen == 0 {
		return true
	}
	pos := 0
	for pos < textLen && len(m.clist) > 0 {
		var r uint32
		var width int
		if text[pos] <= 0x7F {
			r = uint32(text[pos])
			width = 1
		} else {
			r, width, _ = utf8x.DecodeNext(text[pos:])
		}
		nextPos := pos + width
		gen := m.nextGen()
		m.nlist = m.nlist[:0]
		hitMatch := false
		for _, pc := range m.clist {
			in := prog[pc]
			matched := false
			switch in.op {
			case opChar:
				matched = r == in.r
			case opAnyNotNL:
				matched = r != '\n'
			case opAnyChar:
				matched = true
			case opClass:
				matched = matchesClass(r, in.ranges, in.negated)
			}
			if matched {
				if m.addPCs(&m.nlist, pc+1, nextPos, textLen, gen) {
					hitMatch = true
				}
			}
		}
		if hitMatch && nextPos == textLen {
			return true
		}
		m.clist, m.nlist = m.nlist, m.clist
		pos = nextPos
	}
	return false
}

// --- Full PikeVM Capture-Tracking Simulation ---

type pikeThread struct {
	pc    int
	saved []int
}

func cloneSaved(s []int) []int {
	out := make([]int, len(s))
	copy(out, s)
	return out
}

func (re *Regex) findFrom(text []byte, startPos int) (Match, bool) {
	prog := re.prog
	nProg := len(prog)
	textLen := len(text)
	genStamp := make([]int, nProg)
	curGen := 0

	var clist []pikeThread
	var nlist []pikeThread
	var stack []pikeThread

	addThread := func(dst *[]pikeThread, startPC int, saved []int, pos int, gen int) {
		stack = append(stack[:0], pikeThread{pc: startPC, saved: saved})
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if genStamp[top.pc] == gen {
				continue
			}
			genStamp[top.pc] = gen
			in := prog[top.pc]
			switch in.op {
			case opJmp:
				stack = append(stack, pikeThread{pc: in.x, saved: top.saved})
			case opSplit:
				// Push y first so x is popped first (leftmost-first priority!)
				stack = append(stack, pikeThread{pc: in.y, saved: top.saved})
				stack = append(stack, pikeThread{pc: in.x, saved: top.saved})
			case opSave:
				s2 := cloneSaved(top.saved)
				s2[in.slot] = pos
				stack = append(stack, pikeThread{pc: top.pc + 1, saved: s2})
			case opAnchorStart:
				if pos == 0 {
					stack = append(stack, pikeThread{pc: top.pc + 1, saved: top.saved})
				}
			case opAnchorEnd:
				if pos == textLen {
					stack = append(stack, pikeThread{pc: top.pc + 1, saved: top.saved})
				}
			default:
				*dst = append(*dst, top)
			}
		}
	}

	initSaved := make([]int, re.numSlots)
	for i := range initSaved {
		initSaved[i] = -1
	}

	pos := startPos
	curGen++
	addThread(&clist, 0, initSaved, pos, curGen)

	var best []int
	for {
		hasRune := pos < textLen
		var r uint32
		var width int
		if hasRune {
			if text[pos] <= 0x7F {
				r = uint32(text[pos])
				width = 1
			} else {
				r, width, _ = utf8x.DecodeNext(text[pos:])
			}
		}

		curGen++
		nlist = nlist[:0]
		for _, th := range clist {
			in := prog[th.pc]
			switch in.op {
			case opMatch:
				best = th.saved
				goto doneStep
			case opChar:
				if hasRune && r == in.r {
					addThread(&nlist, th.pc+1, th.saved, pos+width, curGen)
				}
			case opAnyNotNL:
				if hasRune && r != '\n' {
					addThread(&nlist, th.pc+1, th.saved, pos+width, curGen)
				}
			case opAnyChar:
				if hasRune {
					addThread(&nlist, th.pc+1, th.saved, pos+width, curGen)
				}
			case opClass:
				if hasRune && matchesClass(r, in.ranges, in.negated) {
					addThread(&nlist, th.pc+1, th.saved, pos+width, curGen)
				}
			}
		}
	doneStep:
		if !hasRune || len(nlist) == 0 {
			break
		}
		clist, nlist = nlist, clist
		pos += width
	}

	if best == nil {
		return Match{}, false
	}
	groups := make([][2]int, re.numGroups+1)
	for g := 0; g <= re.numGroups; g++ {
		groups[g] = [2]int{best[2*g], best[2*g+1]}
	}
	return Match{
		Start:  groups[0][0],
		End:    groups[0][1],
		Groups: groups,
	}, true
}

// FindFirst returns the leftmost-first match in text with capture group spans.
func (re *Regex) FindFirst(text []byte) (Match, bool) {
	return re.findFrom(text, 0)
}

// FindAll returns all non-overlapping matches using RE2/Go-regexp empty-match advancement
// (skipping an empty match at the exact end of a previous non-empty match and advancing 1 scalar).
func (re *Regex) FindAll(text []byte) []Match {
	var out []Match
	pos := 0
	lastNonEmptyEnd := -1

	for pos <= len(text) {
		m, ok := re.findFrom(text, pos)
		if !ok {
			break
		}
		if m.Start == m.End && m.Start == lastNonEmptyEnd {
			// Skip empty match immediately following a non-empty match; advance 1 Unicode scalar.
			if pos >= len(text) {
				break
			}
			_, w, _ := utf8x.DecodeNext(text[pos:])
			if w <= 0 {
				w = 1
			}
			pos += w
			continue
		}
		out = append(out, m)
		if m.End > m.Start {
			lastNonEmptyEnd = m.End
			pos = m.End
		} else {
			if m.End >= len(text) {
				break
			}
			_, w, _ := utf8x.DecodeNext(text[m.End:])
			if w <= 0 {
				w = 1
			}
			pos = m.End + w
		}
	}
	return out
}

func expandTemplate(dst []byte, tmpl string, text []byte, m Match) []byte {
	for i := 0; i < len(tmpl); {
		if tmpl[i] != '$' {
			dst = append(dst, tmpl[i])
			i++
			continue
		}
		if i+1 >= len(tmpl) {
			dst = append(dst, '$')
			break
		}
		next := tmpl[i+1]
		if next == '$' {
			dst = append(dst, '$')
			i += 2
			continue
		}
		if next >= '0' && next <= '9' {
			g := int(next - '0')
			if g < len(m.Groups) && m.Groups[g][0] >= 0 && m.Groups[g][1] >= m.Groups[g][0] {
				dst = append(dst, text[m.Groups[g][0]:m.Groups[g][1]]...)
			}
			i += 2
			continue
		}
		if next == '{' {
			j := i + 2
			for j < len(tmpl) && tmpl[j] >= '0' && tmpl[j] <= '9' {
				j++
			}
			if j > i+2 && j < len(tmpl) && tmpl[j] == '}' {
				gv, ok := coreio.ParseUint64(tmpl[i+2 : j])
				if ok && gv < uint64(len(m.Groups)) {
					g := int(gv)
					if m.Groups[g][0] >= 0 && m.Groups[g][1] >= m.Groups[g][0] {
						dst = append(dst, text[m.Groups[g][0]:m.Groups[g][1]]...)
					}
				}
				i = j + 1
				continue
			}
		}
		dst = append(dst, '$')
		i++
	}
	return dst
}

// ReplaceAll replaces all non-overlapping matches of re in text using template ($0..$9, ${N}, $$).
func (re *Regex) ReplaceAll(text []byte, template string) []byte {
	matches := re.FindAll(text)
	if len(matches) == 0 {
		out := make([]byte, len(text))
		copy(out, text)
		return out
	}
	out := make([]byte, 0, len(text))
	prev := 0
	for _, m := range matches {
		out = append(out, text[prev:m.Start]...)
		out = expandTemplate(out, template, text, m)
		prev = m.End
	}
	out = append(out, text[prev:]...)
	return out
}

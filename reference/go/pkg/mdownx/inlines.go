package mdownx

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// Doubly-linked inline AST node during Phase 2 so delimiter wrapping is O(1).
type inNode struct {
	typ         NodeType
	literal     string
	destination string
	title       string
	prev        *inNode
	next        *inNode
	firstChild  *inNode
	lastChild   *inNode
}

func (n *inNode) toAST() *Node {
	res := &Node{
		Type:        n.typ,
		Literal:     n.literal,
		Destination: n.destination,
		Title:       n.title,
	}
	for ch := n.firstChild; ch != nil; ch = ch.next {
		res.Children = append(res.Children, ch.toAST())
	}
	return res
}

type delim struct {
	ch       byte
	count    int
	origLen  int
	node     *inNode
	canOpen  bool
	canClose bool
	prev     *delim
	next     *delim
}

type bracket struct {
	node            *inNode
	pos             int // byte offset right after '[' or '!['
	delimBottom     *delim
	isImage         bool
	active          bool
	hasBracketAfter bool
	prev            *bracket
}

type inlineParser struct {
	src           string
	pos           int
	refs          *mapx.Map[string, LinkDef]
	head          *inNode
	tail          *inNode
	delimHead     *delim
	delimTail     *delim
	bracketTop   *bracket
	noCloseTicks []bool // anti-quadratic guard for unmatched backtick lengths
}

func parseInlines(raw string, refs *mapx.Map[string, LinkDef]) []*Node {
	if len(raw) == 0 {
		return nil
	}
	ip := &inlineParser{
		src:  raw,
		refs: refs,
	}
	ip.parse()
	ip.processEmphasis(nil)
	ip.mergeAdjacentText(ip.head)

	var out []*Node
	for cur := ip.head; cur != nil; cur = cur.next {
		out = append(out, cur.toAST())
	}
	return out
}

func (ip *inlineParser) appendNode(n *inNode) {
	n.prev = ip.tail
	n.next = nil
	if ip.tail != nil {
		ip.tail.next = n
	} else {
		ip.head = n
	}
	ip.tail = n
}

func (ip *inlineParser) removeNode(n *inNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else if ip.head == n {
		ip.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else if ip.tail == n {
		ip.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (ip *inlineParser) appendText(s string) *inNode {
	if len(s) == 0 {
		return nil
	}
	n := &inNode{typ: NodeText, literal: s}
	ip.appendNode(n)
	return n
}

func (ip *inlineParser) pushDelim(d *delim) {
	d.prev = ip.delimTail
	d.next = nil
	if ip.delimTail != nil {
		ip.delimTail.next = d
	} else {
		ip.delimHead = d
	}
	ip.delimTail = d
}

func (ip *inlineParser) removeDelim(d *delim) {
	if d.prev != nil {
		d.prev.next = d.next
	} else if ip.delimHead == d {
		ip.delimHead = d.next
	}
	if d.next != nil {
		d.next.prev = d.prev
	} else if ip.delimTail == d {
		ip.delimTail = d.prev
	}
	d.prev = nil
	d.next = nil
}

func (ip *inlineParser) mergeAdjacentText(head *inNode) {
	for cur := head; cur != nil; cur = cur.next {
		if cur.firstChild != nil {
			ip.mergeAdjacentText(cur.firstChild)
		}
		if cur.typ == NodeText {
			for cur.next != nil && cur.next.typ == NodeText {
				cur.literal += cur.next.literal
				nxt := cur.next
				cur.next = nxt.next
				if nxt.next != nil {
					nxt.next.prev = cur
				} else if ip.tail == nxt {
					ip.tail = cur
				}
			}
		}
	}
}

func (ip *inlineParser) parse() {
	s := ip.src
	for ip.pos < len(s) {
		c := s[ip.pos]
		switch c {
		case '\n':
			ip.handleNewline()
		case '\\':
			ip.handleBackslash()
		case '`':
			ip.handleBackticks()
		case '*', '_':
			ip.handleDelimRun(c)
		case '[':
			ip.handleOpenBracket(false)
		case '!':
			if ip.pos+1 < len(s) && s[ip.pos+1] == '[' {
				ip.handleOpenBracket(true)
			} else {
				ip.appendText("!")
				ip.pos++
			}
		case ']':
			ip.handleCloseBracket()
		case '<':
			ip.handleAutolink()
		case '&':
			if dec, nextPos, ok := decodeEntityAt(s, ip.pos); ok {
				ip.appendText(dec)
				ip.pos = nextPos
			} else {
				ip.appendText("&")
				ip.pos++
			}
		default:
			start := ip.pos
			ip.pos++
			for ip.pos < len(s) {
				ch := s[ip.pos]
				if ch == '\n' || ch == '\\' || ch == '`' || ch == '*' || ch == '_' ||
					ch == '[' || ch == ']' || ch == '!' || ch == '<' || ch == '&' {
					break
				}
				ip.pos++
			}
			ip.appendText(s[start:ip.pos])
		}
	}
}

func (ip *inlineParser) handleNewline() {
	ip.pos++ // skip '\n'
	// Check trailing spaces on previous text node for hard break (2+ spaces before '\n').
	hard := false
	if ip.tail != nil && ip.tail.typ == NodeText {
		lit := ip.tail.literal
		sp := 0
		for len(lit)-1-sp >= 0 && lit[len(lit)-1-sp] == ' ' {
			sp++
		}
		if sp >= 2 {
			hard = true
		}
		if sp > 0 {
			ip.tail.literal = lit[:len(lit)-sp]
			if len(ip.tail.literal) == 0 {
				ip.removeNode(ip.tail)
			}
		}
	}
	// Strip leading spaces on next line inside paragraph per CommonMark §6.7/§6.8.
	for ip.pos < len(ip.src) && (ip.src[ip.pos] == ' ' || ip.src[ip.pos] == '\t') {
		ip.pos++
	}
	if hard {
		ip.appendNode(&inNode{typ: NodeHardBreak})
	} else {
		ip.appendNode(&inNode{typ: NodeSoftBreak})
	}
}

func (ip *inlineParser) handleBackslash() {
	if ip.pos+1 < len(ip.src) {
		next := ip.src[ip.pos+1]
		if next == '\n' {
			ip.pos += 2
			for ip.pos < len(ip.src) && (ip.src[ip.pos] == ' ' || ip.src[ip.pos] == '\t') {
				ip.pos++
			}
			ip.appendNode(&inNode{typ: NodeHardBreak})
			return
		}
		if isASCIIPunct(next) {
			ip.appendText(ip.src[ip.pos+1 : ip.pos+2])
			ip.pos += 2
			return
		}
	}
	ip.appendText(`\`)
	ip.pos++
}

func (ip *inlineParser) handleBackticks() {
	s := ip.src
	start := ip.pos
	for ip.pos < len(s) && s[ip.pos] == '`' {
		ip.pos++
	}
	tickLen := ip.pos - start
	afterOpen := ip.pos

	if tickLen >= len(ip.noCloseTicks) || !ip.noCloseTicks[tickLen] {
		// Search for matching exact-length backtick run.
		j := afterOpen
		for j < len(s) {
			if s[j] != '`' {
				j++
				continue
			}
			runStart := j
			for j < len(s) && s[j] == '`' {
				j++
			}
			if j-runStart == tickLen {
				raw := s[afterOpen:runStart]
				// Convert '\n' to ' '
				buf := make([]byte, len(raw))
				allSpaces := true
				for k := 0; k < len(raw); k++ {
					ch := raw[k]
					if ch == '\n' {
						ch = ' '
					}
					if ch != ' ' {
						allSpaces = false
					}
					buf[k] = ch
				}
				if len(buf) >= 2 && !allSpaces && buf[0] == ' ' && buf[len(buf)-1] == ' ' {
					buf = buf[1 : len(buf)-1]
				}
				ip.appendNode(&inNode{typ: NodeCode, literal: string(buf)})
				ip.pos = j
				return
			}
		}
		if tickLen < 4096 {
			if tickLen >= len(ip.noCloseTicks) {
				grown := make([]bool, tickLen+1)
				copy(grown, ip.noCloseTicks)
				ip.noCloseTicks = grown
			}
			ip.noCloseTicks[tickLen] = true
		}
	}

	// No closing backtick run of length tickLen: emit literal backticks.
	ip.appendText(s[start:afterOpen])
}

func prevRuneBefore(s string, pos int) uint32 {
	if pos <= 0 {
		return ' '
	}
	// Walk back at most 4 bytes to start of preceding UTF-8 scalar.
	i := pos - 1
	for i > 0 && (s[i]&0xC0) == 0x80 && pos-i < 4 {
		i--
	}
	r, _, ok := utf8x.DecodeNext([]byte(s[i:pos]))
	if !ok {
		return ' '
	}
	return r
}

func nextRuneAt(s string, pos int) uint32 {
	if pos >= len(s) {
		return ' '
	}
	r, _, ok := utf8x.DecodeNext([]byte(s[pos:]))
	if !ok {
		return ' '
	}
	return r
}

func isUnicodeWS(r uint32) bool {
	if r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r' || r == 0x00A0 || r == 0x1680 || r == 0x202F || r == 0x205F || r == 0x3000 {
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func isUnicodePunct(r uint32) bool {
	if r <= 0x7F {
		return isASCIIPunct(byte(r))
	}
	return (r >= 0x2010 && r <= 0x2027) ||
		(r >= 0x2030 && r <= 0x205E) ||
		(r >= 0x3001 && r <= 0x3003) ||
		(r >= 0x3008 && r <= 0x3011) ||
		(r >= 0xFF01 && r <= 0xFF0F) ||
		(r >= 0xFF1A && r <= 0xFF20) ||
		(r >= 0xFF3B && r <= 0xFF40) ||
		(r >= 0xFF5B && r <= 0xFF65)
}

func (ip *inlineParser) handleDelimRun(ch byte) {
	start := ip.pos
	for ip.pos < len(ip.src) && ip.src[ip.pos] == ch {
		ip.pos++
	}
	count := ip.pos - start
	before := prevRuneBefore(ip.src, start)
	after := nextRuneAt(ip.src, ip.pos)

	beforeWS := isUnicodeWS(before)
	afterWS := isUnicodeWS(after)
	beforePunct := isUnicodePunct(before)
	afterPunct := isUnicodePunct(after)

	leftFlanking := !afterWS && (!afterPunct || beforeWS || beforePunct)
	rightFlanking := !beforeWS && (!beforePunct || afterWS || afterPunct)

	var canOpen, canClose bool
	if ch == '_' {
		canOpen = leftFlanking && (!rightFlanking || beforePunct)
		canClose = rightFlanking && (!leftFlanking || afterPunct)
	} else {
		canOpen = leftFlanking
		canClose = rightFlanking
	}

	node := ip.appendText(ip.src[start:ip.pos])
	if canOpen || canClose {
		ip.pushDelim(&delim{
			ch:       ch,
			count:    count,
			origLen:  count,
			node:     node,
			canOpen:  canOpen,
			canClose: canClose,
		})
	}
}

func (ip *inlineParser) handleOpenBracket(isImage bool) {
	var node *inNode
	if isImage {
		node = ip.appendText("![")
		ip.pos += 2
	} else {
		node = ip.appendText("[")
		ip.pos++
	}
	if ip.bracketTop != nil {
		ip.bracketTop.hasBracketAfter = true
	}
	ip.bracketTop = &bracket{
		node:        node,
		pos:         ip.pos,
		delimBottom: ip.delimTail,
		isImage:     isImage,
		active:      true,
		prev:        ip.bracketTop,
	}
}

func (ip *inlineParser) handleCloseBracket() {
	closePos := ip.pos
	ip.pos++ // consume ']'

	opener := ip.bracketTop
	if opener == nil {
		ip.appendText("]")
		return
	}
	if !opener.active {
		ip.bracketTop = opener.prev
		ip.appendText("]")
		return
	}

	s := ip.src
	matched := false
	dest := ""
	title := ""
	endPos := ip.pos

	// 1. Inline link/image: [text](dest "title")
	if ip.pos < len(s) && s[ip.pos] == '(' {
		p := ip.pos + 1
		p = skipInlineWS(s, p)
		if p < len(s) && s[p] == ')' {
			matched = true
			dest = ""
			title = ""
			endPos = p + 1
		} else {
			if dRaw, afterDest, okD := parseLinkDestination(s, p); okD {
				p2 := skipInlineWS(s, afterDest)
				if p2 > afterDest && p2 < len(s) && (s[p2] == '"' || s[p2] == '\'' || s[p2] == '(') {
					if tRaw, afterTitle, okT := parseLinkTitle(s, p2); okT {
						p3 := skipInlineWS(s, afterTitle)
						if p3 < len(s) && s[p3] == ')' {
							matched = true
							dest = percentEncodeURL(unescapeString(dRaw))
							title = unescapeString(tRaw)
							endPos = p3 + 1
						}
					}
				} else if p2 < len(s) && s[p2] == ')' {
					matched = true
					dest = percentEncodeURL(unescapeString(dRaw))
					title = ""
					endPos = p2 + 1
				}
			}
		}
	}

	// 2. Reference links/images: full [text][label], collapsed [label][], shortcut [label]
	if !matched {
		refLabel := ""
		refEnd := ip.pos
		if ip.pos < len(s) && s[ip.pos] == '[' {
			if lbl, afterLbl, okL := parseBracketLabel(s, ip.pos); okL {
				if len(lbl) == 0 {
					// Collapsed reference [label][]
					if !opener.hasBracketAfter {
						refLabel = s[opener.pos:closePos]
						refEnd = afterLbl
					}
				} else {
					// Full reference [text][label]
					refLabel = lbl
					refEnd = afterLbl
				}
			}
		}
		if len(refLabel) == 0 && !opener.hasBracketAfter {
			// Shortcut reference [label] (NOT followed by '[' starting a label)
			if ip.pos >= len(s) || s[ip.pos] != '[' {
				refLabel = s[opener.pos:closePos]
				refEnd = ip.pos
			}
		}
		if len(refLabel) > 0 {
			norm := normalizeRefLabel(refLabel)
			if def, ok := ip.refs.Get(norm); ok {
				matched = true
				dest = def.Destination
				title = def.Title
				endPos = refEnd
			}
		}
	}

	if !matched {
		ip.bracketTop = opener.prev
		ip.appendText("]")
		return
	}

	// Matched link or image!
	ip.pos = endPos
	typ := NodeLink
	if opener.isImage {
		typ = NodeImage
	}
	linkNode := &inNode{
		typ:         typ,
		destination: dest,
		title:       title,
	}

	// Process emphasis strictly inside this link/image BEFORE moving children into linkNode!
	// (Guarantees CommonMark Example 517: *foo [bar*](url) -> *foo <a href="url">bar*</a>)
	ip.processEmphasis(opener.delimBottom)

	// Move all inline nodes after opener.node into linkNode.children.
	firstInside := opener.node.next
	if firstInside != nil {
		firstInside.prev = nil
		linkNode.firstChild = firstInside
		linkNode.lastChild = ip.tail
		ip.tail = opener.node
		opener.node.next = nil
	}

	// Replace opener.node with linkNode.
	prevNode := opener.node.prev
	linkNode.prev = prevNode
	linkNode.next = nil
	if prevNode != nil {
		prevNode.next = linkNode
	} else {
		ip.head = linkNode
	}
	ip.tail = linkNode

	// Pop opener; if this was a Link (not Image), deactivate all earlier non-image '[' brackets!
	ip.bracketTop = opener.prev
	if !opener.isImage {
		for b := ip.bracketTop; b != nil; b = b.prev {
			if !b.isImage {
				b.active = false
			}
		}
	}
}

func skipInlineWS(s string, pos int) int {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n') {
		pos++
	}
	return pos
}

func parseBracketLabel(s string, pos int) (label string, nextPos int, ok bool) {
	if pos >= len(s) || s[pos] != '[' {
		return "", pos, false
	}
	pos++
	start := pos
	for pos < len(s) {
		c := s[pos]
		if c == '\\' && pos+1 < len(s) {
			pos += 2
			continue
		}
		if c == '[' {
			return "", start, false
		}
		if c == ']' {
			if pos-start > 999 {
				return "", start, false
			}
			return s[start:pos], pos + 1, true
		}
		pos++
	}
	return "", start, false
}

func (ip *inlineParser) handleAutolink() {
	s := ip.src
	start := ip.pos + 1
	end := start
	for end < len(s) && s[end] != '>' && s[end] != '<' && s[end] != '\n' && s[end] != ' ' && s[end] != '\t' {
		end++
	}
	if end < len(s) && s[end] == '>' && end > start {
		inner := s[start:end]
		if isURIAutolink(inner) {
			n := &inNode{
				typ:         NodeLink,
				destination: percentEncodeURL(inner),
			}
			txt := &inNode{typ: NodeText, literal: inner}
			n.firstChild = txt
			n.lastChild = txt
			ip.appendNode(n)
			ip.pos = end + 1
			return
		}
		if isEmailAutolink(inner) {
			n := &inNode{
				typ:         NodeLink,
				destination: "mailto:" + inner,
			}
			txt := &inNode{typ: NodeText, literal: inner}
			n.firstChild = txt
			n.lastChild = txt
			ip.appendNode(n)
			ip.pos = end + 1
			return
		}
	}
	// Not a valid autolink -> literal '<' (escaped to &lt; in HTML, 100% XSS-safe!)
	ip.appendText("<")
	ip.pos++
}

func isURIAutolink(s string) bool {
	// Scheme: [A-Za-z][A-Za-z0-9+.-]{1,31} followed by ':'
	colon := -1
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			colon = i
			break
		}
		if s[i] <= 0x20 || s[i] == '<' || s[i] == '>' {
			return false
		}
	}
	if colon < 2 || colon > 32 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z')) {
		return false
	}
	for i := 1; i < colon; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '.' || c == '-') {
			return false
		}
	}
	for i := colon + 1; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == '<' || s[i] == '>' || s[i] == 0x7F {
			return false
		}
	}
	return true
}

func isEmailAutolink(s string) bool {
	at := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '@' {
			if at >= 0 {
				return false
			}
			at = i
		}
	}
	if at <= 0 || at >= len(s)-1 {
		return false
	}
	local := s[:at]
	domain := s[at+1:]
	for i := 0; i < len(local); i++ {
		c := local[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '!' || c == '#' || c == '$' || c == '%' || c == '&' || c == '\'' ||
			c == '*' || c == '+' || c == '/' || c == '=' || c == '?' || c == '^' || c == '_' ||
			c == '`' || c == '{' || c == '|' || c == '}' || c == '~' || c == '-') {
			return false
		}
	}
	// Domain: dot-separated labels of [A-Za-z0-9] ([A-Za-z0-9-]{0,61}[A-Za-z0-9])?
	pos := 0
	for pos < len(domain) {
		lblStart := pos
		for pos < len(domain) && domain[pos] != '.' {
			c := domain[pos]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
			pos++
		}
		lbl := domain[lblStart:pos]
		if len(lbl) == 0 || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		if pos < len(domain) && domain[pos] == '.' {
			pos++
			if pos == len(domain) {
				return false
			}
		}
	}
	return true
}

// processEmphasis implements CommonMark §6.2 with openers_bottom pruning for O(n) worst-case runtime!
func (ip *inlineParser) processEmphasis(stackBottom *delim) {
	var openersBottom [2][3][2]*delim
	for a := 0; a < 2; a++ {
		for b := 0; b < 3; b++ {
			for c := 0; c < 2; c++ {
				openersBottom[a][b][c] = stackBottom
			}
		}
	}

	var closer *delim
	if stackBottom == nil {
		closer = ip.delimHead
	} else {
		closer = stackBottom.next
	}

	for closer != nil {
		if !closer.canClose || (closer.ch != '*' && closer.ch != '_') {
			closer = closer.next
			continue
		}
		chIdx := 0
		if closer.ch == '_' {
			chIdx = 1
		}
		modIdx := closer.origLen % 3
		openIdx := 0
		if closer.canOpen {
			openIdx = 1
		}
		bottom := openersBottom[chIdx][modIdx][openIdx]

		// Search backward from closer.prev down to bottom
		opener := closer.prev
		found := false
		for opener != nil && opener != bottom {
			if opener.ch == closer.ch && opener.canOpen {
				// CommonMark Rule of 3:
				oddMatch := (opener.canClose || closer.canOpen) &&
					closer.origLen%3 != 0 &&
					(opener.origLen+closer.origLen)%3 == 0
				if !oddMatch {
					found = true
					break
				}
			}
			opener = opener.prev
		}

		if found {
			use := 1
			if opener.count >= 2 && closer.count >= 2 {
				use = 2
			}
			opener.count -= use
			closer.count -= use
			opener.node.literal = opener.node.literal[:len(opener.node.literal)-use]
			closer.node.literal = closer.node.literal[use:]

			typ := NodeEmph
			if use == 2 {
				typ = NodeStrong
			}
			emph := &inNode{typ: typ}

			// Splice all nodes strictly between opener.node and closer.node into emph.
			first := opener.node.next
			last := closer.node.prev
			if first != nil && first != closer.node {
				first.prev = nil
				last.next = nil
				emph.firstChild = first
				emph.lastChild = last
			}
			emph.prev = opener.node
			emph.next = closer.node
			opener.node.next = emph
			closer.node.prev = emph

			// Remove all delimiters strictly between opener and closer.
			d := opener.next
			for d != nil && d != closer {
				nxt := d.next
				ip.removeDelim(d)
				d = nxt
			}

			if opener.count == 0 {
				ip.removeNode(opener.node)
				ip.removeDelim(opener)
			}
			if closer.count == 0 {
				nxt := closer.next
				ip.removeNode(closer.node)
				ip.removeDelim(closer)
				closer = nxt
			}
		} else {
			openersBottom[chIdx][modIdx][openIdx] = closer.prev
			nxt := closer.next
			if !closer.canOpen {
				ip.removeDelim(closer)
			}
			closer = nxt
		}
	}

	// Remove all remaining delimiters above stackBottom.
	for ip.delimTail != nil && ip.delimTail != stackBottom {
		ip.removeDelim(ip.delimTail)
	}
}

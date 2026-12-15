package mdownx

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// lineCursor tracks byte position and 4-space tab-stop visual column on a single line.
type lineCursor struct {
	line          string
	pos           int
	col           int
	partialSpaces int // leftover spaces from partially consumed '\t'
}

func newLineCursor(line string) lineCursor {
	return lineCursor{line: line}
}

func (c *lineCursor) indent() (spaces int, nonSpacePos int) {
	spaces = c.partialSpaces
	col := c.col + c.partialSpaces
	i := c.pos
	for i < len(c.line) {
		if c.line[i] == ' ' {
			spaces++
			col++
			i++
		} else if c.line[i] == '\t' {
			step := 4 - (col % 4)
			spaces += step
			col += step
			i++
		} else {
			break
		}
	}
	return spaces, i
}

func (c *lineCursor) isBlank() bool {
	_, idx := c.indent()
	return idx >= len(c.line)
}

func (c *lineCursor) advanceCols(n int) {
	for n > 0 {
		if c.partialSpaces > 0 {
			take := n
			if take > c.partialSpaces {
				take = c.partialSpaces
			}
			c.partialSpaces -= take
			c.col += take
			n -= take
			continue
		}
		if c.pos >= len(c.line) {
			break
		}
		if c.line[c.pos] == ' ' {
			c.pos++
			c.col++
			n--
		} else if c.line[c.pos] == '\t' {
			step := 4 - (c.col % 4)
			c.pos++
			if step <= n {
				c.col += step
				n -= step
			} else {
				c.col += n
				c.partialSpaces = step - n
				n = 0
			}
		} else {
			break
		}
	}
}

func (c *lineCursor) skipAllIndent() {
	c.partialSpaces = 0
	for c.pos < len(c.line) {
		if c.line[c.pos] == ' ' {
			c.pos++
			c.col++
		} else if c.line[c.pos] == '\t' {
			step := 4 - (c.col % 4)
			c.pos++
			c.col += step
		} else {
			break
		}
	}
}

func (c *lineCursor) advanceBytes(n int) {
	c.partialSpaces = 0
	for k := 0; k < n && c.pos < len(c.line); k++ {
		if c.line[c.pos] == '\t' {
			c.col += 4 - (c.col % 4)
		} else {
			c.col++
		}
		c.pos++
	}
}

func (c *lineCursor) remaining() string {
	if c.partialSpaces == 0 {
		return c.line[c.pos:]
	}
	buf := make([]byte, c.partialSpaces+len(c.line)-c.pos)
	for i := 0; i < c.partialSpaces; i++ {
		buf[i] = ' '
	}
	copy(buf[c.partialSpaces:], c.line[c.pos:])
	return string(buf)
}

func trimSpacesTabs(s string) string {
	lo, hi := 0, len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[lo:hi]
}

func trimLeadingSpacesTabs(s string) string {
	lo := 0
	for lo < len(s) && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	return s[lo:]
}

func trimTrailingSpacesTabs(s string) string {
	hi := len(s)
	for hi > 0 && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[:hi]
}

// preprocessInput normalizes \r\n and \r to \n and replaces NUL 0x00 with U+FFFD per CommonMark §2.3.
func preprocessInput(input string) string {
	out := make([]byte, 0, len(input))
	var rep [3]byte
	utf8x.EncodeRune(utf8x.ReplacementRune, rep[:])
	for i := 0; i < len(input); i++ {
		c := input[i]
		if c == 0x00 {
			out = append(out, rep[:]...)
		} else if c == '\r' {
			if i+1 < len(input) && input[i+1] == '\n' {
				i++
			}
			out = append(out, '\n')
		} else {
			out = append(out, c)
		}
	}
	return string(out)
}

func splitMarkdownLines(s string) []string {
	if len(s) == 0 {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// Parse runs the two-phase CommonMark 0.31.2 core parser (Phase 1 blocks -> Phase 2 inlines).
func Parse(markdown string) *Node {
	norm := preprocessInput(markdown)
	lines := splitMarkdownLines(norm)

	doc := &Node{Type: NodeDocument, open: true}
	bp := &blockParser{
		doc:  doc,
		tip:  doc,
		refs: mapx.NewStringMap[LinkDef](),
	}

	for _, line := range lines {
		bp.processLine(line)
	}
	bp.closeUnmatched(doc)
	bp.finalizeBlock(doc)

	// Phase 2: resolve inlines on every leaf heading & paragraph iteratively.
	stack := []*Node{doc}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.Type == NodeHeading || cur.Type == NodeParagraph {
			raw := joinStrings(cur.rawLines, "\n")
			cur.Children = parseInlines(raw, bp.refs)
			cur.rawLines = nil
			continue
		}
		for i := len(cur.Children) - 1; i >= 0; i-- {
			stack = append(stack, cur.Children[i])
		}
	}
	return doc
}

func joinStrings(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	total := len(sep) * (len(parts) - 1)
	for _, p := range parts {
		total += len(p)
	}
	buf := make([]byte, 0, total)
	for i, p := range parts {
		if i > 0 {
			buf = append(buf, sep...)
		}
		buf = append(buf, p...)
	}
	return string(buf)
}

type blockParser struct {
	doc  *Node
	tip  *Node
	refs *mapx.Map[string, LinkDef]
}

func (bp *blockParser) addChild(parent, child *Node) *Node {
	child.parent = parent
	parent.Children = append(parent.Children, child)
	bp.tip = child
	return child
}

func (bp *blockParser) closeUnmatched(until *Node) {
	for bp.tip != until && bp.tip != nil {
		cur := bp.tip
		bp.tip = cur.parent
		bp.finalizeBlock(cur)
	}
}

func (bp *blockParser) finalizeBlock(n *Node) {
	if !n.open {
		return
	}
	n.open = false

	switch n.Type {
	case NodeParagraph:
		bp.extractLinkDefsFromParagraph(n)
		if len(n.rawLines) == 0 {
			// Entire paragraph consisted of link reference definitions; unlink from parent.
			if n.parent != nil {
				ch := n.parent.Children
				for i := len(ch) - 1; i >= 0; i-- {
					if ch[i] == n {
						n.parent.Children = append(ch[:i], ch[i+1:]...)
						break
					}
				}
			}
			return
		}
		// Trim trailing spaces/tabs on last line of paragraph per CommonMark §4.8.
		last := len(n.rawLines) - 1
		n.rawLines[last] = trimTrailingSpacesTabs(n.rawLines[last])

	case NodeCodeBlock:
		if !n.fenced {
			// Indented code block: strip leading and trailing blank lines.
			lo := 0
			for lo < len(n.rawLines) && len(trimSpacesTabs(n.rawLines[lo])) == 0 {
				lo++
			}
			hi := len(n.rawLines)
			for hi > lo && len(trimSpacesTabs(n.rawLines[hi-1])) == 0 {
				hi--
			}
			if lo < hi {
				n.Literal = joinStrings(n.rawLines[lo:hi], "\n") + "\n"
			} else {
				n.Literal = ""
			}
		} else {
			if len(n.rawLines) > 0 {
				n.Literal = joinStrings(n.rawLines, "\n") + "\n"
			} else {
				n.Literal = ""
			}
		}
		n.rawLines = nil

	case NodeList:
		// Determine Tight vs Loose (CommonMark §5.3).
		tight := true
		for i, item := range n.Children {
			if i < len(n.Children)-1 && item.endsWithBlank {
				tight = false
				break
			}
			for j, sub := range item.Children {
				if j < len(item.Children)-1 && sub.endsWithBlank {
					tight = false
					break
				}
			}
			if !tight {
				break
			}
		}
		n.Tight = tight
	}
}

func (bp *blockParser) processLine(line string) {
	cur := newLineCursor(line)
	container := bp.doc
	allMatched := true

	// Step 1: Match existing open containers from root down to tip.
	for len(container.Children) > 0 {
		last := container.Children[len(container.Children)-1]
		if !last.open {
			break
		}
		indent, nextPos := cur.indent()
		blank := nextPos >= len(cur.line)

		switch last.Type {
		case NodeBlockquote:
			if !blank && indent <= 3 && cur.line[nextPos] == '>' {
				cur.skipAllIndent()
				cur.advanceBytes(1) // skip '>'
				// Optional single space (or 1 col of a tab)
				sp, _ := cur.indent()
				if sp > 0 {
					cur.advanceCols(1)
				}
				container = last
				continue
			}
			allMatched = false

		case NodeList:
			container = last
			continue

		case NodeListItem:
			if blank {
				if len(last.Children) == 0 {
					// Blank line immediately on empty list item ends it if already blank
					allMatched = false
				} else {
					cur.skipAllIndent()
					container = last
					continue
				}
			} else if indent >= last.padding {
				cur.advanceCols(last.padding)
				container = last
				continue
			} else {
				allMatched = false
			}

		case NodeCodeBlock:
			if last.fenced {
				if !blank && indent <= 3 && isClosingFence(cur.line[nextPos:], last.fenceChar, last.fenceLen) {
					bp.finalizeBlock(last)
					bp.tip = last.parent
					return
				}
				// Strip up to fenceIndent columns of leading spaces
				strip := indent
				if strip > last.fenceIndent {
					strip = last.fenceIndent
				}
				cur.advanceCols(strip)
				last.rawLines = append(last.rawLines, cur.remaining())
				return
			}
			// Indented code block
			if indent >= 4 {
				cur.advanceCols(4)
				last.rawLines = append(last.rawLines, cur.remaining())
				return
			}
			if blank {
				strip := indent
				if strip > 4 {
					strip = 4
				}
				cur.advanceCols(strip)
				last.rawLines = append(last.rawLines, cur.remaining())
				return
			}
			allMatched = false

		case NodeParagraph:
			if blank {
				allMatched = false
			} else {
				container = last
				continue
			}

		default:
			allMatched = false
		}
		break
	}

	lastMatched := container

	// Step 2: Check for new block starters inside container (when not in a code block).
	// Note: container might be a Paragraph if allMatched==true; track whether paragraph is active.
	for {
		indent, nextPos := cur.indent()
		blank := nextPos >= len(cur.line)
		if blank {
			break
		}

		// 2a. Indented code block (cannot interrupt an active paragraph!)
		if indent >= 4 && container.Type != NodeParagraph && bp.tip.Type != NodeParagraph {
			bp.closeToNonListContainer(container)
			cur.advanceCols(4)
			cb := &Node{
				Type:     NodeCodeBlock,
				open:     true,
				fenced:   false,
				rawLines: []string{cur.remaining()},
			}
			bp.addChild(bp.tip, cb)
			return
		}

		if indent > 3 {
			break
		}

		rest := cur.line[nextPos:]

		// 2b. Blockquote '>'
		if rest[0] == '>' {
			bp.closeToNonListContainer(container)
			cur.skipAllIndent()
			cur.advanceBytes(1)
			if sp, _ := cur.indent(); sp > 0 {
				cur.advanceCols(1)
			}
			bq := &Node{Type: NodeBlockquote, open: true}
			container = bp.addChild(bp.tip, bq)
			allMatched = false
			continue
		}

		// 2c. ATX Heading
		if lvl, content, ok := parseATXHeading(rest); ok {
			bp.closeToNonListContainer(container)
			h := &Node{
				Type:     NodeHeading,
				Level:    lvl,
				open:     false,
				rawLines: []string{content},
			}
			bp.addChild(bp.tip, h)
			bp.tip = h.parent
			return
		}

		// 2d. Fenced Code Block
		if fch, flen, info, ok := parseOpeningFence(rest); ok {
			bp.closeToNonListContainer(container)
			cb := &Node{
				Type:        NodeCodeBlock,
				Info:        info,
				open:        true,
				fenced:      true,
				fenceChar:   fch,
				fenceLen:    flen,
				fenceIndent: indent,
			}
			bp.addChild(bp.tip, cb)
			return
		}

		// 2e. Setext Heading Underline (ONLY when directly continuing a non-empty paragraph!)
		if container.Type == NodeParagraph && allMatched {
			if lvl, ok := parseSetextUnderline(rest); ok {
				bp.extractLinkDefsFromParagraph(container)
				if len(container.rawLines) > 0 {
					// Trim trailing spaces on final line before converting to heading
					lastIdx := len(container.rawLines) - 1
					container.rawLines[lastIdx] = trimTrailingSpacesTabs(container.rawLines[lastIdx])
					container.Type = NodeHeading
					container.Level = lvl
					container.open = false
					bp.tip = container.parent
					return
				}
				// All paragraph text was link ref defs -> unlink empty paragraph & fall through so '---' becomes thematic break!
				parParent := container.parent
				bp.finalizeBlock(container)
				container = parParent
				bp.tip = parParent
			}
		}

		// 2f. Thematic Break
		if isThematicBreak(rest) {
			bp.closeToNonListContainer(container)
			tb := &Node{Type: NodeThematicBreak, open: false}
			bp.addChild(bp.tip, tb)
			bp.tip = tb.parent
			return
		}

		// 2g. List Item
		inPara := container.Type == NodeParagraph || (allMatched && bp.tip.Type == NodeParagraph)
		if lm, ok := parseListMarker(rest, inPara); ok {
			bp.closeToContainer(container)
			cur.skipAllIndent()
			cur.advanceBytes(lm.markerBytes)

			// Calculate padding per CommonMark §5.2
			spAfter, afterPos := cur.indent()
			var padding int
			if afterPos >= len(cur.line) || spAfter >= 5 {
				// Empty item or indented code block immediately after marker: padding = marker + 1
				padding = indent + lm.markerBytes + 1
				if afterPos < len(cur.line) {
					cur.advanceCols(1)
				} else {
					cur.skipAllIndent()
				}
			} else {
				spacesUsed := spAfter
				if spacesUsed < 1 {
					spacesUsed = 1
				}
				padding = indent + lm.markerBytes + spacesUsed
				cur.advanceCols(spacesUsed)
			}

			// Reuse open list container if same type & delimiter, otherwise open new list.
			listNode := bp.tip
			if listNode.Type != NodeList || listNode.Ordered != lm.ordered || listNode.delim != lm.delim {
				if listNode.Type == NodeList {
					bp.finalizeBlock(listNode)
					listNode = listNode.parent
					bp.tip = listNode
				}
				listNode = bp.addChild(bp.tip, &Node{
					Type:    NodeList,
					Ordered: lm.ordered,
					Start:   lm.start,
					Tight:   true,
					delim:   lm.delim,
					open:    true,
				})
			}

			item := &Node{
				Type:    NodeListItem,
				padding: padding,
				open:    true,
			}
			container = bp.addChild(listNode, item)
			allMatched = false
			continue
		}

		break
	}

	// Step 3: Consume remaining text on line (blank, lazy continuation, or paragraph).
	_, remPos := cur.indent()
	blank := remPos >= len(cur.line)

	if blank {
		// Close unmatched blocks (e.g. open paragraph) and mark last child of open containers as ending with blank.
		bp.closeUnmatched(lastMatched)
		if bp.tip.Type == NodeParagraph {
			bp.finalizeBlock(bp.tip)
			bp.tip = bp.tip.parent
		}
		markBlankLine(bp.tip)
		return
	}

	// Lazy paragraph continuation: if we didn't open new blocks and tip is still an open Paragraph!
	if !allMatched && container == lastMatched && bp.tip.Type == NodeParagraph {
		bp.tip.rawLines = append(bp.tip.rawLines, trimLeadingSpacesTabs(cur.remaining()))
		return
	}

	bp.closeUnmatched(container)
	if container.Type == NodeParagraph {
		container.rawLines = append(container.rawLines, trimLeadingSpacesTabs(cur.remaining()))
		return
	}

	// If adding non-blank content to a list directly (shouldn't happen unless list closed), ensure container accepts paragraph.
	if bp.tip.Type == NodeList {
		bp.finalizeBlock(bp.tip)
		bp.tip = bp.tip.parent
	}

	p := &Node{
		Type:     NodeParagraph,
		open:     true,
		rawLines: []string{trimLeadingSpacesTabs(cur.remaining())},
	}
	bp.addChild(bp.tip, p)
}

func (bp *blockParser) closeToContainer(container *Node) {
	if container.Type == NodeParagraph {
		bp.closeUnmatched(container.parent)
	} else {
		bp.closeUnmatched(container)
	}
}

func (bp *blockParser) closeToNonListContainer(container *Node) {
	bp.closeToContainer(container)
	if bp.tip.Type == NodeList {
		bp.finalizeBlock(bp.tip)
		bp.tip = bp.tip.parent
	}
}

func markBlankLine(n *Node) {
	for cur := n; cur != nil; cur = cur.parent {
		cur.lastLineBlank = true
		if len(cur.Children) > 0 {
			last := cur.Children[len(cur.Children)-1]
			last.endsWithBlank = true
		}
	}
}

// --- Block Starter Recognizers ---

func parseATXHeading(rest string) (level int, content string, ok bool) {
	i := 0
	for i < len(rest) && rest[i] == '#' && i < 7 {
		i++
	}
	if i == 0 || i > 6 {
		return 0, "", false
	}
	if i < len(rest) && rest[i] != ' ' && rest[i] != '\t' {
		return 0, "", false
	}
	level = i
	s := trimSpacesTabs(rest[i:])
	// Optional closing sequence of '#' preceded by space/tab (or entire string is '#')
	end := len(s)
	for end > 0 && s[end-1] == '#' {
		end--
	}
	if end < len(s) {
		if end == 0 {
			s = ""
		} else if s[end-1] == ' ' || s[end-1] == '\t' {
			s = trimTrailingSpacesTabs(s[:end])
		}
	}
	return level, s, true
}

func parseOpeningFence(rest string) (fenceChar byte, fenceLen int, info string, ok bool) {
	if len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return 0, 0, "", false
	}
	ch := rest[0]
	i := 0
	for i < len(rest) && rest[i] == ch {
		i++
	}
	if i < 3 {
		return 0, 0, "", false
	}
	infoRaw := rest[i:]
	// Backtick fence info string cannot contain backticks!
	if ch == '`' && coreio.IndexByteString(infoRaw, '`') >= 0 {
		return 0, 0, "", false
	}
	infoTrim := trimSpacesTabs(infoRaw)
	wordEnd := 0
	for wordEnd < len(infoTrim) && infoTrim[wordEnd] != ' ' && infoTrim[wordEnd] != '\t' {
		wordEnd++
	}
	infoWord := unescapeString(infoTrim[:wordEnd])
	return ch, i, infoWord, true
}

func isClosingFence(rest string, fenceChar byte, minLen int) bool {
	i := 0
	for i < len(rest) && rest[i] == fenceChar {
		i++
	}
	if i < minLen {
		return false
	}
	for i < len(rest) {
		if rest[i] != ' ' && rest[i] != '\t' {
			return false
		}
		i++
	}
	return true
}

func parseSetextUnderline(rest string) (level int, ok bool) {
	if len(rest) == 0 || (rest[0] != '=' && rest[0] != '-') {
		return 0, false
	}
	ch := rest[0]
	i := 0
	for i < len(rest) && rest[i] == ch {
		i++
	}
	for i < len(rest) {
		if rest[i] != ' ' && rest[i] != '\t' {
			return 0, false
		}
		i++
	}
	if ch == '=' {
		return 1, true
	}
	return 2, true
}

func isThematicBreak(rest string) bool {
	if len(rest) < 3 || (rest[0] != '-' && rest[0] != '*' && rest[0] != '_') {
		return false
	}
	ch := rest[0]
	count := 0
	for i := 0; i < len(rest); i++ {
		if rest[i] == ch {
			count++
		} else if rest[i] != ' ' && rest[i] != '\t' {
			return false
		}
	}
	return count >= 3
}

type listMarker struct {
	ordered     bool
	start       int
	delim       byte
	markerBytes int
}

func parseListMarker(rest string, interruptingPara bool) (listMarker, bool) {
	if len(rest) == 0 {
		return listMarker{}, false
	}
	// Unordered: '-', '+', '*'
	if rest[0] == '-' || rest[0] == '+' || rest[0] == '*' {
		if len(rest) > 1 && rest[1] != ' ' && rest[1] != '\t' {
			return listMarker{}, false
		}
		if interruptingPara && len(trimSpacesTabs(rest[1:])) == 0 {
			return listMarker{}, false
		}
		return listMarker{ordered: false, delim: rest[0], markerBytes: 1}, true
	}
	// Ordered: 1..9 digits + '.' or ')'
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' && i < 9 {
		i++
	}
	if i == 0 || i >= len(rest) || (rest[i] != '.' && rest[i] != ')') {
		return listMarker{}, false
	}
	delim := rest[i]
	afterMarker := i + 1
	if afterMarker < len(rest) && rest[afterMarker] != ' ' && rest[afterMarker] != '\t' {
		return listMarker{}, false
	}
	startVal, ok := coreio.ParseUint64(rest[:i])
	if !ok {
		return listMarker{}, false
	}
	if interruptingPara {
		if startVal != 1 || len(trimSpacesTabs(rest[afterMarker:])) == 0 {
			return listMarker{}, false
		}
	}
	return listMarker{
		ordered:     true,
		start:       int(startVal),
		delim:       delim,
		markerBytes: afterMarker,
	}, true
}

// --- Link Reference Definitions (CommonMark §4.7) ---

func normalizeRefLabel(raw string) string {
	var out []byte
	inWS := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if len(out) > 0 {
				inWS = true
			}
			continue
		}
		if inWS {
			out = append(out, ' ')
			inWS = false
		}
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		out = append(out, c)
	}
	return string(out)
}

func (bp *blockParser) extractLinkDefsFromParagraph(p *Node) {
	if len(p.rawLines) == 0 {
		return
	}
	text := joinStrings(p.rawLines, "\n")
	pos := 0
	consumedAny := false
	for pos < len(text) {
		label, def, nextPos, ok := parseLinkRefDef(text, pos)
		if !ok {
			break
		}
		consumedAny = true
		norm := normalizeRefLabel(label)
		if len(norm) > 0 && !bp.refs.Has(norm) {
			bp.refs.Put(norm, def)
		}
		pos = nextPos
	}
	if !consumedAny {
		return
	}
	rem := text[pos:]
	if len(rem) == 0 {
		p.rawLines = nil
		return
	}
	p.rawLines = splitMarkdownLines(rem)
}

func parseLinkRefDef(s string, start int) (label string, def LinkDef, nextPos int, ok bool) {
	pos := start
	// Optional 0..3 leading spaces
	sp := 0
	for pos < len(s) && s[pos] == ' ' && sp < 3 {
		pos++
		sp++
	}
	if pos >= len(s) || s[pos] != '[' {
		return "", LinkDef{}, start, false
	}
	pos++ // skip '['
	lblStart := pos
	hasNonWS := false
	for pos < len(s) {
		c := s[pos]
		if c == '\\' && pos+1 < len(s) {
			hasNonWS = true
			pos += 2
			continue
		}
		if c == '[' {
			return "", LinkDef{}, start, false
		}
		if c == ']' {
			break
		}
		if c != ' ' && c != '\t' && c != '\n' {
			hasNonWS = true
		}
		pos++
	}
	if pos >= len(s) || s[pos] != ']' || !hasNonWS || pos-lblStart > 999 {
		return "", LinkDef{}, start, false
	}
	label = s[lblStart:pos]
	pos++ // skip ']'
	if pos >= len(s) || s[pos] != ':' {
		return "", LinkDef{}, start, false
	}
	pos++ // skip ':'

	// Optional whitespace with at most 1 newline
	pos, _ = skipSpacesOptOneNL(s, pos)

	// Parse destination
	destRaw, afterDest, okDest := parseLinkDestination(s, pos)
	if !okDest || len(destRaw) == 0 && (pos >= len(s) || s[pos] != '<') {
		return "", LinkDef{}, start, false
	}
	pos = afterDest

	// Save position right after destination in case optional title fails
	afterDestPos := pos

	// Optional whitespace + title
	wsPos, hadNL := skipSpacesOptOneNL(s, pos)
	title := ""
	hasTitle := false
	if wsPos > pos && wsPos < len(s) && (s[wsPos] == '"' || s[wsPos] == '\'' || s[wsPos] == '(') {
		if tRaw, afterTitle, okT := parseLinkTitle(s, wsPos); okT {
			// Must reach EOL or EOF after title (only spaces/tabs allowed)
			eolPos := afterTitle
			for eolPos < len(s) && (s[eolPos] == ' ' || s[eolPos] == '\t') {
				eolPos++
			}
			if eolPos == len(s) || s[eolPos] == '\n' {
				title = unescapeString(tRaw)
				hasTitle = true
				pos = eolPos
				if pos < len(s) && s[pos] == '\n' {
					pos++
				}
			}
		}
	}

	if !hasTitle {
		// Verify nothing but spaces/tabs until EOL/EOF after destination!
		_ = hadNL
		eolPos := afterDestPos
		for eolPos < len(s) && (s[eolPos] == ' ' || s[eolPos] == '\t') {
			eolPos++
		}
		if eolPos < len(s) && s[eolPos] != '\n' {
			return "", LinkDef{}, start, false
		}
		pos = eolPos
		if pos < len(s) && s[pos] == '\n' {
			pos++
		}
	}

	dest := percentEncodeURL(unescapeString(destRaw))
	return label, LinkDef{Destination: dest, Title: title}, pos, true
}

func skipSpacesOptOneNL(s string, pos int) (int, bool) {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	hadNL := false
	if pos < len(s) && s[pos] == '\n' {
		hadNL = true
		pos++
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
	}
	return pos, hadNL
}

func parseLinkDestination(s string, pos int) (raw string, nextPos int, ok bool) {
	if pos >= len(s) {
		return "", pos, false
	}
	if s[pos] == '<' {
		pos++
		start := pos
		for pos < len(s) {
			c := s[pos]
			if c == '\\' && pos+1 < len(s) {
				pos += 2
				continue
			}
			if c == '\n' || c == '<' {
				return "", start, false
			}
			if c == '>' {
				return s[start:pos], pos + 1, true
			}
			pos++
		}
		return "", start, false
	}
	start := pos
	parens := 0
	for pos < len(s) {
		c := s[pos]
		if c <= 0x20 || c == 0x7F {
			break
		}
		if c == '\\' && pos+1 < len(s) && isASCIIPunct(s[pos+1]) {
			pos += 2
			continue
		}
		if c == '(' {
			parens++
			if parens > 32 {
				return "", start, false
			}
			pos++
			continue
		}
		if c == ')' {
			if parens == 0 {
				break
			}
			parens--
			pos++
			continue
		}
		pos++
	}
	if parens != 0 || pos == start {
		return "", start, false
	}
	return s[start:pos], pos, true
}

func parseLinkTitle(s string, pos int) (raw string, nextPos int, ok bool) {
	if pos >= len(s) {
		return "", pos, false
	}
	open := s[pos]
	var closeCh byte
	switch open {
	case '"':
		closeCh = '"'
	case '\'':
		closeCh = '\''
	case '(':
		closeCh = ')'
	default:
		return "", pos, false
	}
	pos++
	start := pos
	for pos < len(s) {
		c := s[pos]
		if c == '\\' && pos+1 < len(s) && isASCIIPunct(s[pos+1]) {
			pos += 2
			continue
		}
		if open == '(' && c == '(' {
			return "", start, false
		}
		if c == closeCh {
			return s[start:pos], pos + 1, true
		}
		// Blank line inside title is forbidden
		if c == '\n' && pos+1 < len(s) && s[pos+1] == '\n' {
			return "", start, false
		}
		pos++
	}
	return "", start, false
}

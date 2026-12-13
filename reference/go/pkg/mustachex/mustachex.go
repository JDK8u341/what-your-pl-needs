package mustachex

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const DefaultMaxDepth = 64

type tokKind uint8

const (
	tokText tokKind = iota
	tokVar
	tokRawVar
	tokSecOpen
	tokInvOpen
	tokSecClose
	tokComment
	tokDelim
	tokPartial
)

type token struct {
	kind   tokKind
	value  string
	indent string
}

type nodeKind uint8

const (
	nodeText nodeKind = iota
	nodeVar
	nodeRawVar
	nodeSection
	nodeInverted
	nodePartial
)

type astNode struct {
	kind     nodeKind
	value    string
	parts    []string // pre-split dotted lookup segments for Var/RawVar/Section/Inverted
	indent   string
	children []astNode
}

// Template is a compiled Mustache AST ready for repeated rendering.
type Template struct {
	nodes []astNode
}

// PartialLoader loads a partial template body by name.
// Returns ("", false, nil) if the partial does not exist (renders empty string per spec).
type PartialLoader func(name string) (body string, found bool, err error)

// ValidatePartialName rejects path traversal attempts in partial names.
func ValidatePartialName(name string) error {
	if len(name) == 0 {
		return errors.New("mustache: empty partial name")
	}
	if name[0] == '/' {
		return errors.New("mustache: partial name cannot start with '/': " + name)
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' {
			return errors.New("mustache: partial name cannot contain backslash: " + name)
		}
		if name[i] == '.' && i+1 < len(name) && name[i+1] == '.' {
			return errors.New("mustache: partial name cannot contain '..': " + name)
		}
	}
	return nil
}

func indexSubstr(s, sub string, from int) int {
	n := len(s)
	m := len(sub)
	if m == 0 {
		return from
	}
	limit := n - m
	first := sub[0]
	for i := from; i <= limit; i++ {
		if s[i] != first {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			if s[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func splitASCIISpace(s string) []string {
	var out []string
	pos := 0
	for pos < len(s) {
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		if pos >= len(s) {
			break
		}
		start := pos
		for pos < len(s) && s[pos] != ' ' && s[pos] != '\t' {
			pos++
		}
		out = append(out, s[start:pos])
	}
	return out
}

func appendSplitTextLines(dst []token, s string) []token {
	pos := 0
	for pos < len(s) {
		rel := coreio.IndexByteString(s[pos:], '\n')
		if rel < 0 {
			dst = append(dst, token{kind: tokText, value: s[pos:]})
			break
		}
		end := pos + rel + 1
		dst = append(dst, token{kind: tokText, value: s[pos:end]})
		pos = end
	}
	return dst
}

func tokenize(src string) ([]token, error) {
	open := "{{"
	close := "}}"
	pos := 0
	var raw []token

	for pos < len(src) {
		idx := indexSubstr(src, open, pos)
		if idx < 0 {
			raw = appendSplitTextLines(raw, src[pos:])
			break
		}
		if idx > pos {
			raw = appendSplitTextLines(raw, src[pos:idx])
		}
		pos = idx + len(open)

		// Triple mustache {{{ ... }}} only when active delimiters are "{{" and "}}".
		if open == "{{" && close == "}}" && pos < len(src) && src[pos] == '{' {
			end := indexSubstr(src, "}}}", pos+1)
			if end < 0 {
				return nil, errors.New("mustache: unclosed triple mustache")
			}
			name := coreio.TrimASCIISpace(src[pos+1 : end])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty triple mustache tag")
			}
			raw = append(raw, token{kind: tokRawVar, value: name})
			pos = end + 3
			continue
		}

		end := indexSubstr(src, close, pos)
		if end < 0 {
			return nil, errors.New("mustache: unclosed tag")
		}
		inner := src[pos:end]
		pos = end + len(close)
		if len(inner) == 0 {
			return nil, errors.New("mustache: empty tag")
		}

		sigil := inner[0]
		switch sigil {
		case '=':
			if len(inner) < 2 || inner[len(inner)-1] != '=' {
				return nil, errors.New("mustache: malformed set-delimiter tag")
			}
			parts := splitASCIISpace(coreio.TrimASCIISpace(inner[1 : len(inner)-1]))
			if len(parts) != 2 || coreio.IndexByteString(parts[0], '=') >= 0 || coreio.IndexByteString(parts[1], '=') >= 0 {
				return nil, errors.New("mustache: invalid delimiter pair")
			}
			open = parts[0]
			close = parts[1]
			raw = append(raw, token{kind: tokDelim})
		case '!':
			raw = append(raw, token{kind: tokComment})
		case '#':
			name := coreio.TrimASCIISpace(inner[1:])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty section open tag")
			}
			raw = append(raw, token{kind: tokSecOpen, value: name})
		case '^':
			name := coreio.TrimASCIISpace(inner[1:])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty inverted section open tag")
			}
			raw = append(raw, token{kind: tokInvOpen, value: name})
		case '/':
			name := coreio.TrimASCIISpace(inner[1:])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty section close tag")
			}
			raw = append(raw, token{kind: tokSecClose, value: name})
		case '>':
			name := coreio.TrimASCIISpace(inner[1:])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty partial tag")
			}
			raw = append(raw, token{kind: tokPartial, value: name})
		case '&':
			name := coreio.TrimASCIISpace(inner[1:])
			if len(name) == 0 {
				return nil, errors.New("mustache: empty unescaped variable tag")
			}
			raw = append(raw, token{kind: tokRawVar, value: name})
		default:
			name := coreio.TrimASCIISpace(inner)
			if len(name) == 0 {
				return nil, errors.New("mustache: empty variable tag")
			}
			raw = append(raw, token{kind: tokVar, value: name})
		}
	}

	return stripStandaloneLines(raw), nil
}

func isStandaloneEligible(k tokKind) bool {
	return k == tokSecOpen || k == tokInvOpen || k == tokSecClose ||
		k == tokComment || k == tokDelim || k == tokPartial
}

func isOnlyHorizontalWS(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func stripStandaloneLines(raw []token) []token {
	out := make([]token, 0, len(raw))
	lineStart := 0

	flushLine := func(line []token) {
		standaloneCount := 0
		hasVar := false
		hasNonWS := false

		for i, t := range line {
			switch t.kind {
			case tokText:
				body := t.value
				if i == len(line)-1 {
					body = coreio.StripEOLString(body)
				}
				if !isOnlyHorizontalWS(body) {
					hasNonWS = true
				}
			case tokVar, tokRawVar:
				hasVar = true
			default:
				if isStandaloneEligible(t.kind) {
					standaloneCount++
				}
			}
		}

		if standaloneCount > 0 && !hasVar && !hasNonWS {
			// Record leading whitespace before any standalone partial tag; drop all TEXT/COMMENT/DELIM.
			var leadingWS string
			for _, t := range line {
				if t.kind == tokText {
					leadingWS += coreio.StripEOLString(t.value)
					continue
				}
				if t.kind == tokComment || t.kind == tokDelim {
					continue
				}
				if t.kind == tokPartial {
					t.indent = leadingWS
				}
				out = append(out, t)
			}
			return
		}

		for _, t := range line {
			if t.kind == tokComment || t.kind == tokDelim {
				continue
			}
			out = append(out, t)
		}
	}

	for i := 0; i < len(raw); i++ {
		if raw[i].kind == tokText && len(raw[i].value) > 0 && raw[i].value[len(raw[i].value)-1] == '\n' {
			flushLine(raw[lineStart : i+1])
			lineStart = i + 1
		}
	}
	if lineStart < len(raw) {
		flushLine(raw[lineStart:])
	}
	return out
}

func parseTokens(tokens []token) ([]astNode, error) {
	type secFrame struct {
		kind  nodeKind
		name  string
		nodes []astNode
	}
	var stack []secFrame
	var root []astNode

	appendNode := func(n astNode) {
		if len(stack) == 0 {
			root = append(root, n)
		} else {
			top := &stack[len(stack)-1]
			top.nodes = append(top.nodes, n)
		}
	}

	for _, t := range tokens {
		switch t.kind {
		case tokText:
			appendNode(astNode{kind: nodeText, value: t.value})
		case tokVar:
			appendNode(astNode{kind: nodeVar, value: t.value, parts: splitDotsIfNeeded(t.value)})
		case tokRawVar:
			appendNode(astNode{kind: nodeRawVar, value: t.value, parts: splitDotsIfNeeded(t.value)})
		case tokPartial:
			appendNode(astNode{kind: nodePartial, value: t.value, indent: t.indent})
		case tokSecOpen:
			stack = append(stack, secFrame{kind: nodeSection, name: t.value})
		case tokInvOpen:
			stack = append(stack, secFrame{kind: nodeInverted, name: t.value})
		case tokSecClose:
			if len(stack) == 0 {
				return nil, errors.New("mustache: unexpected closing section tag {{/" + t.value + "}}")
			}
			top := stack[len(stack)-1]
			if top.name != t.value {
				return nil, errors.New("mustache: mismatched closing tag {{/" + t.value + "}}, expected {{/" + top.name + "}}")
			}
			stack = stack[:len(stack)-1]
			appendNode(astNode{kind: top.kind, value: top.name, parts: splitDotsIfNeeded(top.name), children: top.nodes})
		}
	}
	if len(stack) > 0 {
		return nil, errors.New("mustache: unclosed section {{#" + stack[len(stack)-1].name + "}}")
	}
	return root, nil
}

// Compile tokenizes, strips standalone lines, and compiles a Mustache template into an AST.
func Compile(src string) (*Template, error) {
	if !utf8x.Validate([]byte(src)) {
		return nil, errors.New("mustache: template is not valid UTF-8")
	}
	// Keep explicit DAG reference to #12 clispec.
	_ = clispec.FlagSpec{}

	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	nodes, err := parseTokens(toks)
	if err != nil {
		return nil, err
	}
	return &Template{nodes: nodes}, nil
}

func splitDots(name string) []string {
	var parts []string
	pos := 0
	for {
		rel := coreio.IndexByteString(name[pos:], '.')
		if rel < 0 {
			parts = append(parts, name[pos:])
			break
		}
		parts = append(parts, name[pos:pos+rel])
		pos += rel + 1
	}
	return parts
}

func splitDotsIfNeeded(name string) []string {
	if name == "." || coreio.IndexByteString(name, '.') < 0 {
		return nil
	}
	return splitDots(name)
}

func lookupContext(stack []*jsonx.Value, name string, parts []string) (*jsonx.Value, bool) {
	if len(stack) == 0 {
		return nil, false
	}
	if name == "." {
		return stack[len(stack)-1], true
	}
	if len(parts) == 0 {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i] != nil && stack[i].Kind == jsonx.KindObject {
				if v, ok := stack[i].ObjGet(name); ok {
					return v, true
				}
			}
		}
		return nil, false
	}
	var cur *jsonx.Value
	found := false
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i] != nil && stack[i].Kind == jsonx.KindObject {
			if v, ok := stack[i].ObjGet(parts[0]); ok {
				cur = v
				found = true
				break
			}
		}
	}
	if !found {
		return nil, false
	}
	for j := 1; j < len(parts); j++ {
		if cur == nil || cur.Kind != jsonx.KindObject {
			return nil, false
		}
		next, ok := cur.ObjGet(parts[j])
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func isTruthy(v *jsonx.Value, found bool) bool {
	if !found || v == nil {
		return false
	}
	switch v.Kind {
	case jsonx.KindNull:
		return false
	case jsonx.KindBool:
		return v.Bool
	case jsonx.KindNumber:
		return true // 0 and 0.0 are TRUTHY per Mustache spec!
	case jsonx.KindString:
		return len(v.Str) > 0
	case jsonx.KindArray:
		return len(v.Arr) > 0
	case jsonx.KindObject:
		return true // even empty {} is TRUTHY per Mustache spec!
	default:
		return false
	}
}

func isCanonicalSmallInt(s string) bool {
	if len(s) == 0 || len(s) > 15 {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 || s[1] == '0' {
			return false
		}
		i = 1
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stringifyValue(v *jsonx.Value, found bool) string {
	if !found || v == nil {
		return ""
	}
	switch v.Kind {
	case jsonx.KindString:
		return v.Str
	case jsonx.KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case jsonx.KindNumber:
		if isCanonicalSmallInt(v.NumRaw) {
			return v.NumRaw
		}
		if s, err := jsonx.FormatJCSNumber(v.NumRaw); err == nil {
			return s
		}
		return v.NumRaw
	default:
		return ""
	}
}

func writeHTMLEscaped(bw *coreio.BufWriter, s string) error {
	start := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '>':
			esc = "&gt;"
		case '"':
			esc = "&quot;"
		default:
			continue
		}
		if i > start {
			if err := bw.WriteString(s[start:i]); err != nil {
				return err
			}
		}
		if err := bw.WriteString(esc); err != nil {
			return err
		}
		start = i + 1
	}
	if start < len(s) {
		return bw.WriteString(s[start:])
	}
	return nil
}

func applyPartialIndent(src, indent string) string {
	if len(indent) == 0 || len(src) == 0 {
		return src
	}
	var out []byte
	out = append(out, indent...)
	start := 0
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' && i+1 < len(src) {
			out = append(out, src[start:i+1]...)
			out = append(out, indent...)
			start = i + 1
		}
	}
	if start < len(src) {
		out = append(out, src[start:]...)
	}
	return string(out)
}

type renderState struct {
	partials     PartialLoader
	partialCache *mapx.Map[string, *Template]
	missingCache *mapx.Map[string, bool]
	maxDepth     int
	out          *coreio.BufWriter
}

func (rs *renderState) loadCompiledPartial(name, indent string) (*Template, bool, error) {
	if err := ValidatePartialName(name); err != nil {
		return nil, false, err
	}
	cacheKey := name
	if len(indent) > 0 {
		cacheKey = name + "\x00" + indent
	}
	if tmpl, ok := rs.partialCache.Get(cacheKey); ok {
		return tmpl, true, nil
	}
	if rs.missingCache.Has(name) {
		return nil, false, nil
	}
	if rs.partials == nil {
		rs.missingCache.Put(name, true)
		return nil, false, nil
	}
	body, found, err := rs.partials(name)
	if err != nil {
		return nil, false, err
	}
	if !found {
		rs.missingCache.Put(name, true)
		return nil, false, nil
	}
	indented := applyPartialIndent(body, indent)
	tmpl, err := Compile(indented)
	if err != nil {
		return nil, false, err
	}
	rs.partialCache.Put(cacheKey, tmpl)
	return tmpl, true, nil
}

func (rs *renderState) renderNodes(nodes []astNode, stack []*jsonx.Value, depth int) error {
	for i := range nodes {
		n := &nodes[i]
		switch n.kind {
		case nodeText:
			if err := rs.out.WriteString(n.value); err != nil {
				return err
			}
		case nodeVar:
			v, ok := lookupContext(stack, n.value, n.parts)
			if err := writeHTMLEscaped(rs.out, stringifyValue(v, ok)); err != nil {
				return err
			}
		case nodeRawVar:
			v, ok := lookupContext(stack, n.value, n.parts)
			if err := rs.out.WriteString(stringifyValue(v, ok)); err != nil {
				return err
			}
		case nodeSection:
			v, ok := lookupContext(stack, n.value, n.parts)
			if !isTruthy(v, ok) {
				continue
			}
			if v.Kind == jsonx.KindArray {
				for _, elem := range v.Arr {
					stack = append(stack, elem)
					if err := rs.renderNodes(n.children, stack, depth); err != nil {
						return err
					}
					stack = stack[:len(stack)-1]
				}
			} else {
				stack = append(stack, v)
				if err := rs.renderNodes(n.children, stack, depth); err != nil {
					return err
				}
				stack = stack[:len(stack)-1]
			}
		case nodeInverted:
			v, ok := lookupContext(stack, n.value, n.parts)
			if !isTruthy(v, ok) {
				if err := rs.renderNodes(n.children, stack, depth); err != nil {
					return err
				}
			}
		case nodePartial:
			if depth >= rs.maxDepth {
				return errors.New("mustache: max partial recursion depth exceeded")
			}
			ptmpl, found, err := rs.loadCompiledPartial(n.value, n.indent)
			if err != nil {
				return err
			}
			if found {
				if err := rs.renderNodes(ptmpl.nodes, stack, depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RenderTo renders tmpl with root JSON context data directly into bw.
func RenderTo(tmpl *Template, data *jsonx.Value, partials PartialLoader, maxDepth int, bw *coreio.BufWriter) error {
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	rs := &renderState{
		partials:     partials,
		partialCache: mapx.NewStringMap[*Template](),
		missingCache: mapx.NewStringMap[bool](),
		maxDepth:     maxDepth,
		out:          bw,
	}
	stack := make([]*jsonx.Value, 1, 16)
	stack[0] = data
	if err := rs.renderNodes(tmpl.nodes, stack, 0); err != nil {
		return err
	}
	return bw.Flush()
}

// Render renders tmpl and returns the resulting string.
func Render(tmpl *Template, data *jsonx.Value, partials PartialLoader, maxDepth int) (string, error) {
	var buf memWriter
	bw := coreio.NewBufWriter(&buf)
	if err := RenderTo(tmpl, data, partials, maxDepth, bw); err != nil {
		return "", err
	}
	return string(buf.data), nil
}

type memWriter struct {
	data []byte
}

func (m *memWriter) Write(p []byte) (int, error) {
	m.data = append(m.data, p...)
	return len(p), nil
}

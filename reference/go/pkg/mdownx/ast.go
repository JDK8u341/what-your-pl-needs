package mdownx

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// NodeType identifies a CommonMark AST block or inline node.
type NodeType uint8

const (
	NodeDocument NodeType = iota
	NodeHeading
	NodeParagraph
	NodeBlockquote
	NodeList
	NodeListItem
	NodeCodeBlock
	NodeThematicBreak
	NodeText
	NodeCode
	NodeEmph
	NodeStrong
	NodeLink
	NodeImage
	NodeSoftBreak
	NodeHardBreak
)

func (t NodeType) String() string {
	switch t {
	case NodeDocument:
		return "document"
	case NodeHeading:
		return "heading"
	case NodeParagraph:
		return "paragraph"
	case NodeBlockquote:
		return "blockquote"
	case NodeList:
		return "list"
	case NodeListItem:
		return "list_item"
	case NodeCodeBlock:
		return "code_block"
	case NodeThematicBreak:
		return "thematic_break"
	case NodeText:
		return "text"
	case NodeCode:
		return "code"
	case NodeEmph:
		return "emph"
	case NodeStrong:
		return "strong"
	case NodeLink:
		return "link"
	case NodeImage:
		return "image"
	case NodeSoftBreak:
		return "soft_break"
	case NodeHardBreak:
		return "hard_break"
	default:
		return "unknown"
	}
}

// Node represents a block or inline node in the CommonMark AST.
type Node struct {
	Type        NodeType
	Level       int    // heading: 1..6
	Ordered     bool   // list
	Start       int    // ordered list start number
	Tight       bool   // list
	Info        string // code_block info word
	Literal     string // code_block, text, code
	Destination string // link, image
	Title       string // link, image
	Children    []*Node

	// Phase 1 internal block parsing metadata
	open          bool
	parent        *Node
	rawLines      []string
	delim         byte // list marker char ('-', '+', '*', '.', ')')
	padding       int  // list_item content column offset
	fenced        bool
	fenceChar     byte
	fenceLen      int
	fenceIndent   int
	lastLineBlank bool
	endsWithBlank bool
}

// LinkDef holds a parsed link reference definition.
type LinkDef struct {
	Destination string
	Title       string
}

func isASCIIPunct(b byte) bool {
	return (b >= '!' && b <= '/') ||
		(b >= ':' && b <= '@') ||
		(b >= '[' && b <= '`') ||
		(b >= '{' && b <= '~')
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func hexValByte(b byte) uint32 {
	switch {
	case b >= '0' && b <= '9':
		return uint32(b - '0')
	case b >= 'a' && b <= 'f':
		return uint32(b-'a') + 10
	default:
		return uint32(b-'A') + 10
	}
}

func appendHTMLAttrEscaped(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			dst = append(dst, "&amp;"...)
		case '<':
			dst = append(dst, "&lt;"...)
		case '>':
			dst = append(dst, "&gt;"...)
		case '"':
			dst = append(dst, "&quot;"...)
		default:
			dst = append(dst, s[i])
		}
	}
	return dst
}

// percentEncodeURL percent-encodes unsafe URL characters while preserving valid %XX escapes.
func percentEncodeURL(u string) string {
	_ = pathurl.URL{}
	const hex = "0123456789ABCDEF"
	out := make([]byte, 0, len(u))
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c == '%' && i+2 < len(u) && isHexByte(u[i+1]) && isHexByte(u[i+2]) {
			out = append(out, u[i], u[i+1], u[i+2])
			i += 2
			continue
		}
		if isSafeURLByte(c) {
			out = append(out, c)
		} else {
			out = append(out, '%', hex[c>>4], hex[c&0x0F])
		}
	}
	return string(out)
}

func isSafeURLByte(c byte) bool {
	if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '-', '.', '_', '~', ':', '/', '?', '#', '@', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=':
		return true
	}
	return false
}

// decodeEntityAt attempts to decode a numeric character reference or pinned named entity at s[pos] == '&'.
// Returns (decodedUTF8, nextPos, matched).
func decodeEntityAt(s string, pos int) (string, int, bool) {
	if pos >= len(s) || s[pos] != '&' {
		return "", pos, false
	}
	// Numeric character reference: &#digits; or &#xhex;
	if pos+2 < len(s) && s[pos+1] == '#' {
		i := pos + 2
		if s[i] == 'x' || s[i] == 'X' {
			i++
			start := i
			for i < len(s) && isHexByte(s[i]) && i-start < 6 {
				i++
			}
			if i > start && i < len(s) && s[i] == ';' {
				var cp uint32
				for j := start; j < i; j++ {
					cp = (cp << 4) | hexValByte(s[j])
				}
				if cp == 0 || !utf8x.ValidScalar(cp) {
					cp = utf8x.ReplacementRune
				}
				var buf [4]byte
				n := utf8x.EncodeRune(cp, buf[:])
				return string(buf[:n]), i + 1, true
			}
			return "", pos, false
		}
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' && i-start < 7 {
			i++
		}
		if i > start && i < len(s) && s[i] == ';' {
			v, ok := coreio.ParseUint64(s[start:i])
			cp := uint32(utf8x.ReplacementRune)
			if ok && v > 0 && v <= uint64(utf8x.MaxRune) && utf8x.ValidScalar(uint32(v)) {
				cp = uint32(v)
			}
			var buf [4]byte
			n := utf8x.EncodeRune(cp, buf[:])
			return string(buf[:n]), i + 1, true
		}
		return "", pos, false
	}

	// Pinned named entities
	end := pos + 1
	for end < len(s) && ((s[end] >= 'a' && s[end] <= 'z') || (s[end] >= 'A' && s[end] <= 'Z')) && end-(pos+1) <= 10 {
		end++
	}
	if end < len(s) && s[end] == ';' {
		name := s[pos+1 : end]
		switch name {
		case "amp":
			return "&", end + 1, true
		case "lt":
			return "<", end + 1, true
		case "gt":
			return ">", end + 1, true
		case "quot":
			return "\"", end + 1, true
		case "apos":
			return "'", end + 1, true
		case "nbsp":
			return "\u00A0", end + 1, true
		case "copy":
			return "©", end + 1, true
		case "mdash":
			return "—", end + 1, true
		case "ndash":
			return "–", end + 1, true
		case "hellip":
			return "…", end + 1, true
		}
	}
	return "", pos, false
}

// unescapeString resolves backslash ASCII punctuation escapes and pinned/numeric entities.
func unescapeString(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]) {
			out = append(out, s[i+1])
			i += 2
			continue
		}
		if s[i] == '&' {
			if dec, next, ok := decodeEntityAt(s, i); ok {
				out = append(out, dec...)
				i = next
				continue
			}
		}
		out = append(out, s[i])
		i++
	}
	return string(out)
}

func appendPlainText(dst []byte, children []*Node) []byte {
	for _, ch := range children {
		switch ch.Type {
		case NodeText, NodeCode:
			dst = append(dst, ch.Literal...)
		case NodeSoftBreak, NodeHardBreak:
			dst = append(dst, '\n')
		default:
			dst = appendPlainText(dst, ch.Children)
		}
	}
	return dst
}

// RenderHTML renders a parsed CommonMark AST into byte-exact XSS-safe HTML5.
func RenderHTML(doc *Node) string {
	_ = clispec.FlagSpec{}
	if doc == nil {
		return ""
	}
	var out []byte
	renderChildren(&out, doc.Children, false)
	return string(out)
}

func renderChildren(out *[]byte, children []*Node, tight bool) {
	for _, n := range children {
		renderNode(out, n, tight)
	}
}

func renderNode(out *[]byte, n *Node, inTightList bool) {
	switch n.Type {
	case NodeDocument:
		renderChildren(out, n.Children, false)

	case NodeHeading:
		lvl := byte('0' + n.Level)
		*out = append(*out, '<', 'h', lvl, '>')
		renderChildren(out, n.Children, false)
		*out = append(*out, '<', '/', 'h', lvl, '>', '\n')

	case NodeParagraph:
		if inTightList {
			renderChildren(out, n.Children, false)
		} else {
			*out = append(*out, "<p>"...)
			renderChildren(out, n.Children, false)
			*out = append(*out, "</p>\n"...)
		}

	case NodeThematicBreak:
		*out = append(*out, "<hr />\n"...)

	case NodeBlockquote:
		*out = append(*out, "<blockquote>\n"...)
		renderChildren(out, n.Children, false)
		*out = append(*out, "</blockquote>\n"...)

	case NodeCodeBlock:
		if len(n.Info) > 0 {
			*out = append(*out, `<pre><code class="language-`...)
			*out = appendHTMLAttrEscaped(*out, n.Info)
			*out = append(*out, `">`...)
		} else {
			*out = append(*out, "<pre><code>"...)
		}
		*out = appendHTMLAttrEscaped(*out, n.Literal)
		*out = append(*out, "</code></pre>\n"...)

	case NodeList:
		if n.Ordered {
			if n.Start != 1 {
				*out = append(*out, `<ol start="`...)
				*out = append(*out, coreio.FormatUintDecimal(uint64(n.Start))...)
				*out = append(*out, "\">\n"...)
			} else {
				*out = append(*out, "<ol>\n"...)
			}
			for _, item := range n.Children {
				renderListItem(out, item, n.Tight)
			}
			*out = append(*out, "</ol>\n"...)
		} else {
			*out = append(*out, "<ul>\n"...)
			for _, item := range n.Children {
				renderListItem(out, item, n.Tight)
			}
			*out = append(*out, "</ul>\n"...)
		}

	case NodeListItem:
		renderListItem(out, n, inTightList)

	case NodeText:
		*out = appendHTMLAttrEscaped(*out, n.Literal)

	case NodeCode:
		*out = append(*out, "<code>"...)
		*out = appendHTMLAttrEscaped(*out, n.Literal)
		*out = append(*out, "</code>"...)

	case NodeEmph:
		*out = append(*out, "<em>"...)
		renderChildren(out, n.Children, false)
		*out = append(*out, "</em>"...)

	case NodeStrong:
		*out = append(*out, "<strong>"...)
		renderChildren(out, n.Children, false)
		*out = append(*out, "</strong>"...)

	case NodeLink:
		*out = append(*out, `<a href="`...)
		*out = appendHTMLAttrEscaped(*out, n.Destination)
		*out = append(*out, '"')
		if len(n.Title) > 0 {
			*out = append(*out, ` title="`...)
			*out = appendHTMLAttrEscaped(*out, n.Title)
			*out = append(*out, '"')
		}
		*out = append(*out, '>')
		renderChildren(out, n.Children, false)
		*out = append(*out, "</a>"...)

	case NodeImage:
		*out = append(*out, `<img src="`...)
		*out = appendHTMLAttrEscaped(*out, n.Destination)
		*out = append(*out, `" alt="`...)
		alt := appendPlainText(nil, n.Children)
		*out = appendHTMLAttrEscaped(*out, string(alt))
		*out = append(*out, '"')
		if len(n.Title) > 0 {
			*out = append(*out, ` title="`...)
			*out = appendHTMLAttrEscaped(*out, n.Title)
			*out = append(*out, '"')
		}
		*out = append(*out, " />"...)

	case NodeSoftBreak:
		*out = append(*out, '\n')

	case NodeHardBreak:
		*out = append(*out, "<br />\n"...)
	}
}

func renderListItem(out *[]byte, item *Node, tight bool) {
	if len(item.Children) == 0 {
		*out = append(*out, "<li></li>\n"...)
		return
	}
	if !tight {
		*out = append(*out, "<li>\n"...)
		renderChildren(out, item.Children, false)
		*out = append(*out, "</li>\n"...)
		return
	}
	// Tight list item per CommonMark 0.31.2:
	// First paragraph directly follows <li> without <p> or newline;
	// any subsequent block (e.g. nested list) starts on a new line.
	*out = append(*out, "<li>"...)
	for i, ch := range item.Children {
		if ch.Type == NodeParagraph {
			if i > 0 {
				*out = append(*out, '\n')
			}
			renderChildren(out, ch.Children, false)
		} else {
			if i == 0 {
				*out = append(*out, '\n')
			} else if item.Children[i-1].Type == NodeParagraph {
				*out = append(*out, '\n')
			}
			renderNode(out, ch, false)
		}
	}
	*out = append(*out, "</li>\n"...)
}

// ToJSON converts a CommonMark AST Node to its deterministic SPEC JSON value.
func (n *Node) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("type", jsonx.StringVal(n.Type.String()))

	switch n.Type {
	case NodeDocument, NodeParagraph, NodeBlockquote, NodeListItem, NodeEmph, NodeStrong:
		obj.ObjSet("children", childrenToJSON(n.Children))
	case NodeHeading:
		obj.ObjSet("level", jsonx.IntVal(int64(n.Level)))
		obj.ObjSet("children", childrenToJSON(n.Children))
	case NodeList:
		obj.ObjSet("ordered", jsonx.BoolVal(n.Ordered))
		if n.Ordered {
			obj.ObjSet("start", jsonx.IntVal(int64(n.Start)))
		}
		obj.ObjSet("tight", jsonx.BoolVal(n.Tight))
		obj.ObjSet("children", childrenToJSON(n.Children))
	case NodeCodeBlock:
		obj.ObjSet("info", jsonx.StringVal(n.Info))
		obj.ObjSet("literal", jsonx.StringVal(n.Literal))
	case NodeText, NodeCode:
		obj.ObjSet("literal", jsonx.StringVal(n.Literal))
	case NodeLink, NodeImage:
		obj.ObjSet("destination", jsonx.StringVal(n.Destination))
		obj.ObjSet("title", jsonx.StringVal(n.Title))
		obj.ObjSet("children", childrenToJSON(n.Children))
	case NodeThematicBreak, NodeSoftBreak, NodeHardBreak:
		// No extra fields
	}
	return obj
}

func childrenToJSON(children []*Node) *jsonx.Value {
	arr := make([]*jsonx.Value, len(children))
	for i, ch := range children {
		arr[i] = ch.ToJSON()
	}
	return jsonx.ArrayVal(arr)
}

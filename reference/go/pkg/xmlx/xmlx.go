package xmlx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const (
	XMLNamespaceURI   = "http://www.w3.org/XML/1998/namespace"
	XMLNSNamespaceURI = "http://www.w3.org/2000/xmlns/"

	DefaultMaxDepth            = 256
	DefaultMaxEntityExpansions = 10000
	DefaultMaxEntityBytes      = 1048576
)

// EventKind identifies a StAX XML pull event.
type EventKind uint8

const (
	EventStart EventKind = iota
	EventEnd
	EventText
	EventCDATA
	EventComment
	EventPI
)

// Attr represents one namespace-resolved XML attribute.
type Attr struct {
	QName string
	NS    string
	Local string
	Value string
}

// NSDecl represents one namespace declaration (Prefix=="" for default xmlns).
type NSDecl struct {
	Prefix string
	URI    string
}

// Event is a single XML pull-parser event.
type Event struct {
	Kind        EventKind
	QName       string
	NS          string
	Local       string
	Attrs       []Attr
	CanonicalNS []NSDecl // non-redundant xmlns declarations sorted by prefix (for C14N)
	Value       string   // text / cdata / comment / PI data
	Target      string   // PI target
	OutsideRoot bool     // true if PI occurred before/after root element
	BeforeRoot  bool     // true if PI occurred before root element
}

// Options configures PullParser limits.
type Options struct {
	MaxDepth            int
	MaxEntityExpansions int
	MaxEntityBytes      int
}

type elemInfo struct {
	qname string
	ns    string
	local string
}

type nsFrame struct {
	bindings *mapx.Map[string, string]
}

// PullParser streams W3C XML 1.0 + Namespaces 1.0 events in O(depth) memory.
type PullParser struct {
	sr            *runeStream
	opts          Options
	elemStack     []elemInfo
	nsStack       []nsFrame
	dtdEntities   *mapx.Map[string, string]
	distinctNS    *mapx.Map[string, bool]
	expCount      int
	expBytes      int
	seenRoot      bool
	closedRoot    bool
	seenDoctype   bool
	atDocStart    bool
	pendingEnd    *elemInfo
	elementCount  uint64
	maxDepthSeen  int
	textScratch   []byte
	entityScratch []byte
}

// NewPullParser initializes a streaming PullParser over br.
func NewPullParser(br *coreio.BufReader, opts Options) *PullParser {
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = DefaultMaxDepth
	}
	if opts.MaxEntityExpansions <= 0 {
		opts.MaxEntityExpansions = DefaultMaxEntityExpansions
	}
	if opts.MaxEntityBytes <= 0 {
		opts.MaxEntityBytes = DefaultMaxEntityBytes
	}
	// Keep explicit DAG reference to #12 clispec and #11 jsonx.
	_ = clispec.FlagSpec{}

	rootNS := mapx.NewStringMap[string]()
	rootNS.Put("xml", XMLNamespaceURI)
	rootNS.Put("", "")

	return &PullParser{
		sr:          newRuneStream(br),
		opts:        opts,
		nsStack:     []nsFrame{{bindings: rootNS}},
		dtdEntities: mapx.NewStringMap[string](),
		distinctNS:  mapx.NewStringMap[bool](),
		atDocStart:  true,
	}
}

// Stats returns (elements, maxDepth, distinctNonEmptyNamespaces).
func (p *PullParser) Stats() (uint64, int, int) {
	return p.elementCount, p.maxDepthSeen, p.distinctNS.Len()
}

// runeStream decodes UTF-8 scalars incrementally from coreio.BufReader,
// strips optional leading BOM, normalizes \r\n and \r -> \n, and validates XML 1.0 Char.
type runeStream struct {
	br         *coreio.BufReader
	bomChecked bool
	peeked     [16]uint32
	peekLen    int
	eof        bool
}

func newRuneStream(br *coreio.BufReader) *runeStream {
	return &runeStream{br: br}
}

func isValidXMLChar(cp uint32) bool {
	return cp == 0x9 || cp == 0xA || cp == 0xD ||
		(cp >= 0x20 && cp <= 0xD7FF) ||
		(cp >= 0xE000 && cp <= 0xFFFD) ||
		(cp >= 0x10000 && cp <= 0x10FFFF)
}

func (rs *runeStream) readRawRune() (uint32, bool, error) {
	if !rs.bomChecked {
		rs.bomChecked = true
		if _, err := rs.br.ConsumePrefix([]byte{0xEF, 0xBB, 0xBF}); err != nil {
			return 0, false, err
		}
	}
	b0, err := rs.br.ReadByte()
	if err == io.EOF {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, err
	}
	if b0 <= 0x7F {
		if b0 == '\r' {
			// Normalize \r\n and standalone \r to \n (XML 1.0 §2.11).
			if next, perr := rs.br.PeekByte(); perr == nil && next == '\n' {
				_, _ = rs.br.ReadByte()
			}
			return '\n', false, nil
		}
		cp := uint32(b0)
		if !isValidXMLChar(cp) {
			return 0, false, errors.New("xml: illegal XML 1.0 control character")
		}
		return cp, false, nil
	}

	var seq [4]byte
	seq[0] = b0
	need := 0
	switch {
	case b0 >= 0xC2 && b0 <= 0xDF:
		need = 2
	case b0 >= 0xE0 && b0 <= 0xEF:
		need = 3
	case b0 >= 0xF0 && b0 <= 0xF4:
		need = 4
	default:
		return 0, false, errors.New("xml: invalid UTF-8 lead byte")
	}
	for i := 1; i < need; i++ {
		bi, rerr := rs.br.ReadByte()
		if rerr != nil {
			return 0, false, errors.New("xml: truncated UTF-8 sequence")
		}
		seq[i] = bi
	}
	cp, w, ok := utf8x.DecodeNext(seq[:need])
	if !ok || w != need {
		return 0, false, errors.New("xml: ill-formed UTF-8 sequence")
	}
	if !isValidXMLChar(cp) {
		return 0, false, errors.New("xml: illegal XML 1.0 character")
	}
	return cp, false, nil
}

func (rs *runeStream) fillPeek(k int) error {
	for rs.peekLen < k && !rs.eof {
		cp, eof, err := rs.readRawRune()
		if err != nil {
			return err
		}
		if eof {
			rs.eof = true
			break
		}
		rs.peeked[rs.peekLen] = cp
		rs.peekLen++
	}
	return nil
}

func (rs *runeStream) peekAt(idx int) (uint32, bool, error) {
	if err := rs.fillPeek(idx + 1); err != nil {
		return 0, false, err
	}
	if idx >= rs.peekLen {
		return 0, true, nil
	}
	return rs.peeked[idx], false, nil
}

func (rs *runeStream) next() (uint32, bool, error) {
	if rs.peekLen == 0 {
		if rs.eof {
			return 0, true, nil
		}
		cp, eof, err := rs.readRawRune()
		if eof {
			rs.eof = true
		}
		return cp, eof, err
	}
	cp := rs.peeked[0]
	for i := 1; i < rs.peekLen; i++ {
		rs.peeked[i-1] = rs.peeked[i]
	}
	rs.peekLen--
	return cp, false, nil
}

func (rs *runeStream) matchPrefix(s string) (bool, error) {
	if err := rs.fillPeek(len(s)); err != nil {
		return false, err
	}
	if rs.peekLen < len(s) {
		return false, nil
	}
	for i := 0; i < len(s); i++ {
		if rs.peeked[i] != uint32(s[i]) {
			return false, nil
		}
	}
	return true, nil
}

func (rs *runeStream) consumeN(n int) {
	for i := 0; i < n; i++ {
		_, _, _ = rs.next()
	}
}

func appendRuneUTF8(dst []byte, cp uint32) []byte {
	if cp <= 0x7F {
		return append(dst, byte(cp))
	}
	var tmp [4]byte
	w := utf8x.EncodeRune(cp, tmp[:])
	return append(dst, tmp[:w]...)
}

func isXMLWS(cp uint32) bool {
	return cp == ' ' || cp == '\t' || cp == '\n' || cp == '\r'
}

func isNameStartChar(cp uint32) bool {
	return cp == ':' || cp == '_' ||
		(cp >= 'A' && cp <= 'Z') || (cp >= 'a' && cp <= 'z') ||
		(cp >= 0xC0 && cp <= 0xD6) || (cp >= 0xD8 && cp <= 0xF6) ||
		(cp >= 0xF8 && cp <= 0x2FF) || (cp >= 0x370 && cp <= 0x37D) ||
		(cp >= 0x37F && cp <= 0x1FFF) || (cp >= 0x200C && cp <= 0x200D) ||
		(cp >= 0x2070 && cp <= 0x218F) || (cp >= 0x2C00 && cp <= 0x2FEF) ||
		(cp >= 0x3001 && cp <= 0xD7FF) || (cp >= 0xF900 && cp <= 0xFDCF) ||
		(cp >= 0xFDF0 && cp <= 0xFFFD) || (cp >= 0x10000 && cp <= 0xEFFFF)
}

func isNameChar(cp uint32) bool {
	return isNameStartChar(cp) || cp == '-' || cp == '.' ||
		(cp >= '0' && cp <= '9') || cp == 0xB7 ||
		(cp >= 0x0300 && cp <= 0x036F) || (cp >= 0x203F && cp <= 0x2040)
}

func (p *PullParser) skipWS() (bool, error) {
	skipped := false
	for {
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return skipped, err
		}
		if eof || !isXMLWS(cp) {
			return skipped, nil
		}
		_, _, _ = p.sr.next()
		skipped = true
	}
}

func (p *PullParser) readName() (string, error) {
	cp, eof, err := p.sr.peekAt(0)
	if err != nil {
		return "", err
	}
	if eof || !isNameStartChar(cp) {
		return "", errors.New("xml: expected valid XML name")
	}
	var buf []byte
	for {
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return "", err
		}
		if eof || !isNameChar(cp) {
			break
		}
		_, _, _ = p.sr.next()
		buf = appendRuneUTF8(buf, cp)
	}
	return string(buf), nil
}

func splitQName(qname string) (prefix, local string, err error) {
	colon := coreio.IndexByteString(qname, ':')
	if colon < 0 {
		return "", qname, nil
	}
	if colon == 0 || colon == len(qname)-1 {
		return "", "", errors.New("xml: malformed QName: " + qname)
	}
	if coreio.IndexByteString(qname[colon+1:], ':') >= 0 {
		return "", "", errors.New("xml: QName contains multiple colons: " + qname)
	}
	return qname[:colon], qname[colon+1:], nil
}

func (p *PullParser) lookupNS(prefix string, depthLimit int) (string, bool) {
	for i := depthLimit - 1; i >= 0; i-- {
		if p.nsStack[i].bindings == nil {
			continue
		}
		if uri, ok := p.nsStack[i].bindings.Get(prefix); ok {
			return uri, true
		}
	}
	return "", false
}

// NextEvent returns the next XML pull event, or (Event{}, true, nil) on clean EOF.
func (p *PullParser) NextEvent() (Event, bool, error) {
	if p.pendingEnd != nil {
		ev := *p.pendingEnd
		p.pendingEnd = nil
		p.elemStack = p.elemStack[:len(p.elemStack)-1]
		p.nsStack = p.nsStack[:len(p.nsStack)-1]
		if len(p.elemStack) == 0 {
			p.closedRoot = true
		}
		return Event{
			Kind:  EventEnd,
			QName: ev.qname,
			NS:    ev.ns,
			Local: ev.local,
		}, false, nil
	}

	for {
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return Event{}, false, err
		}
		if eof {
			if len(p.elemStack) > 0 {
				return Event{}, false, errors.New("xml: unclosed element at EOF: " + p.elemStack[len(p.elemStack)-1].qname)
			}
			if !p.seenRoot {
				return Event{}, false, errors.New("xml: document has no root element")
			}
			return Event{}, true, nil
		}

		if cp != '<' {
			p.atDocStart = false
			text, err := p.readText()
			if err != nil {
				return Event{}, false, err
			}
			if len(p.elemStack) == 0 {
				// Outside root element: only XML whitespace allowed!
				for i := 0; i < len(text); i++ {
					if !isXMLWS(uint32(text[i])) {
						return Event{}, false, errors.New("xml: non-whitespace character data outside root element")
					}
				}
				continue
			}
			if len(text) == 0 {
				continue
			}
			return Event{Kind: EventText, Value: text}, false, nil
		}

		// Starts with '<'
		if ok, err := p.sr.matchPrefix("<!--"); err != nil {
			return Event{}, false, err
		} else if ok {
			p.atDocStart = false
			body, err := p.parseComment()
			if err != nil {
				return Event{}, false, err
			}
			return Event{Kind: EventComment, Value: body}, false, nil
		}

		if ok, err := p.sr.matchPrefix("<![CDATA["); err != nil {
			return Event{}, false, err
		} else if ok {
			p.atDocStart = false
			if len(p.elemStack) == 0 {
				return Event{}, false, errors.New("xml: CDATA section is not allowed outside root element")
			}
			body, err := p.parseCDATA()
			if err != nil {
				return Event{}, false, err
			}
			return Event{Kind: EventCDATA, Value: body}, false, nil
		}

		if ok, err := p.sr.matchPrefix("<?"); err != nil {
			return Event{}, false, err
		} else if ok {
			isStart := p.atDocStart
			p.atDocStart = false
			target, data, isXMLDecl, err := p.parsePI(isStart)
			if err != nil {
				return Event{}, false, err
			}
			if isXMLDecl {
				continue
			}
			return Event{
				Kind:        EventPI,
				Target:      target,
				Value:       data,
				OutsideRoot: len(p.elemStack) == 0,
				BeforeRoot:  !p.seenRoot,
			}, false, nil
		}

		if ok, err := p.sr.matchPrefix("<!DOCTYPE"); err != nil {
			return Event{}, false, err
		} else if ok {
			p.atDocStart = false
			if p.seenRoot || p.seenDoctype {
				return Event{}, false, errors.New("xml: unexpected <!DOCTYPE>")
			}
			p.seenDoctype = true
			if err := p.parseDoctype(); err != nil {
				return Event{}, false, err
			}
			continue
		}

		if ok, err := p.sr.matchPrefix("</"); err != nil {
			return Event{}, false, err
		} else if ok {
			p.atDocStart = false
			ev, err := p.parseEndTag()
			return ev, false, err
		}

		// Start tag
		p.atDocStart = false
		ev, err := p.parseStartTag()
		return ev, false, err
	}
}

func (p *PullParser) parseComment() (string, error) {
	p.sr.consumeN(4) // "<!--"
	var buf []byte
	for {
		cp, eof, err := p.sr.next()
		if err != nil {
			return "", err
		}
		if eof {
			return "", errors.New("xml: unterminated comment")
		}
		if cp == '-' {
			n1, eof1, err := p.sr.peekAt(0)
			if err != nil {
				return "", err
			}
			if !eof1 && n1 == '-' {
				_, _, _ = p.sr.next()
				n2, eof2, err := p.sr.next()
				if err != nil {
					return "", err
				}
				if eof2 || n2 != '>' {
					return "", errors.New("xml: '--' is forbidden inside comments")
				}
				return string(buf), nil
			}
		}
		buf = appendRuneUTF8(buf, cp)
	}
}

func (p *PullParser) parseCDATA() (string, error) {
	p.sr.consumeN(9) // "<![CDATA["
	var buf []byte
	for {
		if ok, err := p.sr.matchPrefix("]]>"); err != nil {
			return "", err
		} else if ok {
			p.sr.consumeN(3)
			return string(buf), nil
		}
		cp, eof, err := p.sr.next()
		if err != nil {
			return "", err
		}
		if eof {
			return "", errors.New("xml: unterminated CDATA section")
		}
		buf = appendRuneUTF8(buf, cp)
	}
}

func (p *PullParser) parsePI(allowXMLDecl bool) (target, data string, isXMLDecl bool, err error) {
	p.sr.consumeN(2) // "<?"
	target, err = p.readName()
	if err != nil {
		return "", "", false, errors.New("xml: invalid processing instruction target")
	}
	if coreio.IndexByteString(target, ':') >= 0 {
		return "", "", false, errors.New("xml: PI target cannot contain ':'")
	}
	lower := coreio.ToLowerASCII(target)
	if lower == "xml" {
		if !allowXMLDecl || target != "xml" {
			return "", "", false, errors.New("xml: reserved 'xml' PI target not allowed here")
		}
		isXMLDecl = true
	}

	cp, eof, err := p.sr.peekAt(0)
	if err != nil {
		return "", "", false, err
	}
	if eof {
		return "", "", false, errors.New("xml: unterminated PI")
	}
	if cp == '?' {
		if ok, err := p.sr.matchPrefix("?>"); err != nil {
			return "", "", false, err
		} else if ok {
			p.sr.consumeN(2)
			return target, "", isXMLDecl, nil
		}
		return "", "", false, errors.New("xml: expected whitespace or '?>' after PI target")
	}
	if !isXMLWS(cp) {
		return "", "", false, errors.New("xml: expected whitespace after PI target")
	}
	_, _ = p.skipWS()

	var buf []byte
	for {
		if ok, err := p.sr.matchPrefix("?>"); err != nil {
			return "", "", false, err
		} else if ok {
			p.sr.consumeN(2)
			return target, string(buf), isXMLDecl, nil
		}
		c, eof, err := p.sr.next()
		if err != nil {
			return "", "", false, err
		}
		if eof {
			return "", "", false, errors.New("xml: unterminated PI")
		}
		buf = appendRuneUTF8(buf, c)
	}
}

func (p *PullParser) parseDoctype() error {
	p.sr.consumeN(9) // "<!DOCTYPE"
	ws, err := p.skipWS()
	if err != nil {
		return err
	}
	if !ws {
		return errors.New("xml: expected whitespace after <!DOCTYPE")
	}
	if _, err := p.readName(); err != nil {
		return errors.New("xml: invalid DOCTYPE root name")
	}
	_, err = p.skipWS()
	if err != nil {
		return err
	}

	// Reject external DTD subset (SYSTEM / PUBLIC).
	if ok, _ := p.sr.matchPrefix("SYSTEM"); ok {
		return errors.New("xml: external SYSTEM DTD rejected (XXE defense)")
	}
	if ok, _ := p.sr.matchPrefix("PUBLIC"); ok {
		return errors.New("xml: external PUBLIC DTD rejected (XXE defense)")
	}

	cp, eof, err := p.sr.peekAt(0)
	if err != nil {
		return err
	}
	if eof {
		return errors.New("xml: unterminated DOCTYPE")
	}
	if cp == '[' {
		_, _, _ = p.sr.next()
		if err := p.parseInternalSubset(); err != nil {
			return err
		}
		_, err = p.skipWS()
		if err != nil {
			return err
		}
	}

	cp, eof, err = p.sr.next()
	if err != nil {
		return err
	}
	if eof || cp != '>' {
		return errors.New("xml: expected '>' closing DOCTYPE")
	}
	return nil
}

func (p *PullParser) parseInternalSubset() error {
	for {
		_, err := p.skipWS()
		if err != nil {
			return err
		}
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return err
		}
		if eof {
			return errors.New("xml: unterminated DTD internal subset")
		}
		if cp == ']' {
			_, _, _ = p.sr.next()
			return nil
		}
		if ok, _ := p.sr.matchPrefix("<!--"); ok {
			if _, err := p.parseComment(); err != nil {
				return err
			}
			continue
		}
		if ok, _ := p.sr.matchPrefix("<?"); ok {
			if _, _, _, err := p.parsePI(false); err != nil {
				return err
			}
			continue
		}
		if ok, _ := p.sr.matchPrefix("<!ENTITY"); ok {
			if err := p.parseEntityDecl(); err != nil {
				return err
			}
			continue
		}
		if ok, _ := p.sr.matchPrefix("<!"); ok {
			// Skip other DTD declarations (ELEMENT, ATTLIST, NOTATION) respecting quotes.
			p.sr.consumeN(2)
			var quote uint32
			for {
				c, eof, err := p.sr.next()
				if err != nil {
					return err
				}
				if eof {
					return errors.New("xml: unterminated DTD declaration")
				}
				if quote != 0 {
					if c == quote {
						quote = 0
					}
					continue
				}
				if c == '"' || c == '\'' {
					quote = c
				} else if c == '>' {
					break
				}
			}
			continue
		}
		return errors.New("xml: unexpected token in DTD internal subset")
	}
}

func (p *PullParser) parseEntityDecl() error {
	p.sr.consumeN(8) // "<!ENTITY"
	ws, err := p.skipWS()
	if err != nil || !ws {
		return errors.New("xml: expected whitespace after <!ENTITY")
	}
	cp, eof, err := p.sr.peekAt(0)
	if err != nil || eof {
		return errors.New("xml: truncated <!ENTITY")
	}
	if cp == '%' {
		return errors.New("xml: parameter entities are not supported")
	}
	name, err := p.readName()
	if err != nil {
		return errors.New("xml: invalid entity name")
	}
	ws, err = p.skipWS()
	if err != nil || !ws {
		return errors.New("xml: expected whitespace after entity name")
	}

	// Reject SYSTEM / PUBLIC external entities (XXE defense!).
	if ok, _ := p.sr.matchPrefix("SYSTEM"); ok {
		return errors.New("xml: external SYSTEM entity rejected (XXE defense)")
	}
	if ok, _ := p.sr.matchPrefix("PUBLIC"); ok {
		return errors.New("xml: external PUBLIC entity rejected (XXE defense)")
	}

	q, eof, err := p.sr.next()
	if err != nil || eof || (q != '"' && q != '\'') {
		return errors.New("xml: expected quoted entity value")
	}
	var valBuf []byte
	for {
		c, eof, err := p.sr.next()
		if err != nil {
			return err
		}
		if eof {
			return errors.New("xml: unterminated entity value")
		}
		if c == q {
			break
		}
		valBuf = appendRuneUTF8(valBuf, c)
	}
	_, err = p.skipWS()
	if err != nil {
		return err
	}
	endC, eof, err := p.sr.next()
	if err != nil || eof || endC != '>' {
		return errors.New("xml: expected '>' closing <!ENTITY>")
	}
	if !p.dtdEntities.Has(name) {
		p.dtdEntities.Put(name, string(valBuf))
	}
	return nil
}

func parseCharRef(ref string) (uint32, error) {
	if len(ref) < 2 || ref[0] != '#' {
		return 0, errors.New("xml: invalid character reference")
	}
	var cp uint64
	if ref[1] == 'x' {
		hex := ref[2:]
		if len(hex) == 0 {
			return 0, errors.New("xml: empty hex character reference")
		}
		for i := 0; i < len(hex); i++ {
			c := hex[i]
			var d uint64
			switch {
			case c >= '0' && c <= '9':
				d = uint64(c - '0')
			case c >= 'a' && c <= 'f':
				d = uint64(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = uint64(c-'A') + 10
			default:
				return 0, errors.New("xml: invalid hex char ref")
			}
			cp = cp*16 + d
			if cp > 0x10FFFF {
				return 0, errors.New("xml: character reference out of Unicode range")
			}
		}
	} else {
		dec := ref[1:]
		if len(dec) == 0 {
			return 0, errors.New("xml: empty decimal character reference")
		}
		for i := 0; i < len(dec); i++ {
			c := dec[i]
			if c < '0' || c > '9' {
				return 0, errors.New("xml: invalid decimal char ref")
			}
			cp = cp*10 + uint64(c-'0')
			if cp > 0x10FFFF {
				return 0, errors.New("xml: character reference out of Unicode range")
			}
		}
	}
	if !isValidXMLChar(uint32(cp)) {
		return 0, errors.New("xml: character reference decodes to illegal XML 1.0 Char")
	}
	return uint32(cp), nil
}

func (p *PullParser) expandRef(ref string, active *mapx.Map[string, bool], out *[]byte, inAttr bool) error {
	if len(ref) == 0 {
		return errors.New("xml: empty entity reference")
	}
	if ref[0] == '#' {
		cp, err := parseCharRef(ref)
		if err != nil {
			return err
		}
		*out = appendRuneUTF8(*out, cp)
		return nil
	}
	switch ref {
	case "amp":
		*out = append(*out, '&')
		return nil
	case "lt":
		*out = append(*out, '<')
		return nil
	case "gt":
		*out = append(*out, '>')
		return nil
	case "quot":
		*out = append(*out, '"')
		return nil
	case "apos":
		*out = append(*out, '\'')
		return nil
	}

	body, ok := p.dtdEntities.Get(ref)
	if !ok {
		return errors.New("xml: unknown entity reference &" + ref + ";")
	}
	if active == nil {
		active = mapx.NewStringMap[bool]()
	}
	if active.Has(ref) {
		return errors.New("xml: recursive entity reference &" + ref + ";")
	}
	p.expCount++
	if p.expCount > p.opts.MaxEntityExpansions {
		return errors.New("xml: DTD entity expansion count budget exceeded")
	}

	active.Put(ref, true)
	defer active.Delete(ref)

	pos := 0
	for pos < len(body) {
		amp := coreio.IndexByteString(body[pos:], '&')
		if amp < 0 {
			chunk := body[pos:]
			p.expBytes += len(chunk)
			if p.expBytes > p.opts.MaxEntityBytes {
				return errors.New("xml: DTD entity expansion byte budget exceeded")
			}
			if inAttr {
				for i := 0; i < len(chunk); i++ {
					b := chunk[i]
					if b == '<' {
						return errors.New("xml: '<' forbidden inside attribute value")
					}
					if b == '\t' || b == '\n' || b == '\r' {
						*out = append(*out, ' ')
					} else {
						*out = append(*out, b)
					}
				}
			} else {
				*out = append(*out, chunk...)
			}
			break
		}
		if amp > 0 {
			chunk := body[pos : pos+amp]
			p.expBytes += len(chunk)
			if p.expBytes > p.opts.MaxEntityBytes {
				return errors.New("xml: DTD entity expansion byte budget exceeded")
			}
			if inAttr {
				for i := 0; i < len(chunk); i++ {
					b := chunk[i]
					if b == '<' {
						return errors.New("xml: '<' forbidden inside attribute value")
					}
					if b == '\t' || b == '\n' || b == '\r' {
						*out = append(*out, ' ')
					} else {
						*out = append(*out, b)
					}
				}
			} else {
				*out = append(*out, chunk...)
			}
		}
		semi := coreio.IndexByteString(body[pos+amp+1:], ';')
		if semi < 0 {
			return errors.New("xml: unterminated entity reference inside DTD entity " + ref)
		}
		subRef := body[pos+amp+1 : pos+amp+1+semi]
		beforeLen := len(*out)
		if err := p.expandRef(subRef, active, out, inAttr); err != nil {
			return err
		}
		if len(subRef) > 0 && subRef[0] == '#' {
			p.expBytes += len(*out) - beforeLen
			if p.expBytes > p.opts.MaxEntityBytes {
				return errors.New("xml: DTD entity expansion byte budget exceeded")
			}
		}
		pos = pos + amp + 1 + semi + 1
	}
	return nil
}

func (p *PullParser) readEntityRefName() (string, error) {
	// '&' already consumed; read until ';'.
	buf := p.entityScratch[:0]
	for {
		cp, eof, err := p.sr.next()
		if err != nil {
			return "", err
		}
		if eof {
			return "", errors.New("xml: unterminated entity reference")
		}
		if cp == ';' {
			p.entityScratch = buf[:0]
			return string(buf), nil
		}
		if len(buf) > 128 || cp == '&' || cp == '<' || isXMLWS(cp) {
			return "", errors.New("xml: malformed entity reference")
		}
		buf = appendRuneUTF8(buf, cp)
	}
}

func (p *PullParser) readText() (string, error) {
	buf := p.textScratch[:0]
	bracketCount := 0

	for {
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return "", err
		}
		if eof || cp == '<' {
			break
		}
		_, _, _ = p.sr.next()

		if cp == '&' {
			bracketCount = 0
			ref, err := p.readEntityRefName()
			if err != nil {
				return "", err
			}
			if err := p.expandRef(ref, nil, &buf, false); err != nil {
				return "", err
			}
			continue
		}
		if cp == ']' {
			bracketCount++
		} else if cp == '>' && bracketCount >= 2 {
			return "", errors.New("xml: ']]>' is forbidden in ordinary character data")
		} else {
			bracketCount = 0
		}
		buf = appendRuneUTF8(buf, cp)
	}
	p.textScratch = buf[:0]
	return string(buf), nil
}

func (p *PullParser) readAttrValue() (string, error) {
	q, eof, err := p.sr.next()
	if err != nil || eof || (q != '"' && q != '\'') {
		return "", errors.New("xml: expected quoted attribute value")
	}
	buf := p.textScratch[:0]
	for {
		cp, eof, err := p.sr.next()
		if err != nil {
			return "", err
		}
		if eof {
			return "", errors.New("xml: unterminated attribute value")
		}
		if cp == q {
			p.textScratch = buf[:0]
			return string(buf), nil
		}
		if cp == '<' {
			return "", errors.New("xml: '<' is forbidden inside attribute value")
		}
		if cp == '&' {
			ref, err := p.readEntityRefName()
			if err != nil {
				return "", err
			}
			if err := p.expandRef(ref, nil, &buf, true); err != nil {
				return "", err
			}
			continue
		}
		// XML 1.0 §3.3.3 attribute value whitespace normalization (literal \t/\n/\r -> ' ').
		if cp == '\t' || cp == '\n' || cp == '\r' {
			buf = append(buf, ' ')
		} else {
			buf = appendRuneUTF8(buf, cp)
		}
	}
}

func (p *PullParser) parseStartTag() (Event, error) {
	_, _, _ = p.sr.next() // consume '<'
	if len(p.elemStack) == 0 {
		if p.closedRoot {
			return Event{}, errors.New("xml: multiple root elements are forbidden")
		}
		p.seenRoot = true
	}

	qname, err := p.readName()
	if err != nil {
		return Event{}, errors.New("xml: invalid start tag name")
	}
	if len(p.elemStack)+1 > p.opts.MaxDepth {
		return Event{}, errors.New("xml: maximum element nesting depth exceeded")
	}

	type rawAttr struct {
		name string
		val  string
	}
	var rawAttrs []rawAttr
	var seenRaw *mapx.Map[string, bool]
	selfClosing := false

	for {
		ws, err := p.skipWS()
		if err != nil {
			return Event{}, err
		}
		cp, eof, err := p.sr.peekAt(0)
		if err != nil {
			return Event{}, err
		}
		if eof {
			return Event{}, errors.New("xml: unterminated start tag")
		}
		if cp == '>' {
			_, _, _ = p.sr.next()
			break
		}
		if cp == '/' {
			_, _, _ = p.sr.next()
			cp2, eof2, err := p.sr.next()
			if err != nil || eof2 || cp2 != '>' {
				return Event{}, errors.New("xml: expected '>' after '/' in self-closing tag")
			}
			selfClosing = true
			break
		}
		if !ws {
			return Event{}, errors.New("xml: expected whitespace before attribute name")
		}
		aname, err := p.readName()
		if err != nil {
			return Event{}, errors.New("xml: invalid attribute name")
		}
		if seenRaw == nil {
			seenRaw = mapx.NewStringMap[bool]()
		}
		if seenRaw.Has(aname) {
			return Event{}, errors.New("xml: duplicate attribute: " + aname)
		}
		seenRaw.Put(aname, true)
		_, _ = p.skipWS()
		eq, eof, err := p.sr.next()
		if err != nil || eof || eq != '=' {
			return Event{}, errors.New("xml: expected '=' after attribute name " + aname)
		}
		_, _ = p.skipWS()
		aval, err := p.readAttrValue()
		if err != nil {
			return Event{}, err
		}
		rawAttrs = append(rawAttrs, rawAttr{name: aname, val: aval})
	}

	// Process xmlns declarations and push new namespace frame (lazy map allocation for O(depth) speed).
	parentDepth := len(p.nsStack)
	var frame nsFrame
	var canonicalNS []NSDecl
	var regularRaw []rawAttr

	for _, ra := range rawAttrs {
		if ra.name == "xmlns" {
			if ra.val == XMLNamespaceURI || ra.val == XMLNSNamespaceURI {
				return Event{}, errors.New("xml: reserved URI cannot be bound to default xmlns")
			}
			if frame.bindings == nil {
				frame.bindings = mapx.NewStringMap[string]()
			}
			frame.bindings.Put("", ra.val)
			if len(ra.val) > 0 {
				p.distinctNS.Put(ra.val, true)
			}
			parentURI, _ := p.lookupNS("", parentDepth)
			if ra.val != parentURI {
				canonicalNS = append(canonicalNS, NSDecl{Prefix: "", URI: ra.val})
			}
			continue
		}
		if len(ra.name) > 6 && ra.name[:6] == "xmlns:" {
			pref := ra.name[6:]
			if len(pref) == 0 || coreio.IndexByteString(pref, ':') >= 0 {
				return Event{}, errors.New("xml: invalid namespace prefix: " + ra.name)
			}
			if pref == "xmlns" {
				return Event{}, errors.New("xml: prefix 'xmlns' is reserved")
			}
			if len(ra.val) == 0 {
				return Event{}, errors.New("xml: empty URI forbidden for xmlns:" + pref)
			}
			if pref == "xml" && ra.val != XMLNamespaceURI {
				return Event{}, errors.New("xml: prefix 'xml' cannot be rebound")
			}
			if pref != "xml" && (ra.val == XMLNamespaceURI || ra.val == XMLNSNamespaceURI) {
				return Event{}, errors.New("xml: reserved namespace URI cannot be bound to " + pref)
			}
			if frame.bindings == nil {
				frame.bindings = mapx.NewStringMap[string]()
			}
			frame.bindings.Put(pref, ra.val)
			p.distinctNS.Put(ra.val, true)
			parentURI, hasParent := p.lookupNS(pref, parentDepth)
			if !hasParent || ra.val != parentURI {
				canonicalNS = append(canonicalNS, NSDecl{Prefix: pref, URI: ra.val})
			}
			continue
		}
		regularRaw = append(regularRaw, ra)
	}

	if len(canonicalNS) > 1 {
		sortx.SortStable(canonicalNS, func(a, b NSDecl) int {
			return coreio.CompareStrings(a.Prefix, b.Prefix)
		})
	}

	p.nsStack = append(p.nsStack, frame)
	curDepth := len(p.nsStack)

	// Resolve element QName.
	elemPref, elemLocal, err := splitQName(qname)
	if err != nil {
		return Event{}, err
	}
	if elemPref == "xmlns" || (elemPref == "" && elemLocal == "xmlns") {
		return Event{}, errors.New("xml: reserved prefix/name 'xmlns'")
	}
	var elemNS string
	if elemPref != "" {
		uri, ok := p.lookupNS(elemPref, curDepth)
		if !ok {
			return Event{}, errors.New("xml: unbound element prefix: " + elemPref)
		}
		elemNS = uri
	} else {
		elemNS, _ = p.lookupNS("", curDepth)
	}

	// Resolve regular attributes (unprefixed attrs NEVER inherit default xmlns!).
	var attrs []Attr
	if len(regularRaw) > 0 {
		attrs = make([]Attr, 0, len(regularRaw))
		var seenExpanded *mapx.Map[string, bool]
		if len(regularRaw) > 1 {
			seenExpanded = mapx.NewStringMap[bool]()
		}
		for _, ra := range regularRaw {
			apref, alocal, err := splitQName(ra.name)
			if err != nil {
				return Event{}, err
			}
			var ans string
			if apref != "" {
				uri, ok := p.lookupNS(apref, curDepth)
				if !ok {
					return Event{}, errors.New("xml: unbound attribute prefix: " + apref)
				}
				ans = uri
			}
			if seenExpanded != nil {
				expKey := ans + "\x00" + alocal
				if seenExpanded.Has(expKey) {
					return Event{}, errors.New("xml: duplicate expanded attribute (" + ans + ", " + alocal + ")")
				}
				seenExpanded.Put(expKey, true)
			}
			attrs = append(attrs, Attr{
				QName: ra.name,
				NS:    ans,
				Local: alocal,
				Value: ra.val,
			})
		}
	}

	info := elemInfo{qname: qname, ns: elemNS, local: elemLocal}
	p.elemStack = append(p.elemStack, info)
	p.elementCount++
	if len(p.elemStack) > p.maxDepthSeen {
		p.maxDepthSeen = len(p.elemStack)
	}
	if selfClosing {
		cp := info
		p.pendingEnd = &cp
	}

	return Event{
		Kind:        EventStart,
		QName:       qname,
		NS:          elemNS,
		Local:       elemLocal,
		Attrs:       attrs,
		CanonicalNS: canonicalNS,
	}, nil
}

func (p *PullParser) parseEndTag() (Event, error) {
	p.sr.consumeN(2) // "</"
	qname, err := p.readName()
	if err != nil {
		return Event{}, errors.New("xml: invalid end tag name")
	}
	_, err = p.skipWS()
	if err != nil {
		return Event{}, err
	}
	cp, eof, err := p.sr.next()
	if err != nil || eof || cp != '>' {
		return Event{}, errors.New("xml: expected '>' closing end tag")
	}
	if len(p.elemStack) == 0 {
		return Event{}, errors.New("xml: unexpected closing tag </" + qname + ">")
	}
	top := p.elemStack[len(p.elemStack)-1]
	if top.qname != qname {
		return Event{}, errors.New("xml: mismatched closing tag </" + qname + ">, expected </" + top.qname + ">")
	}
	p.elemStack = p.elemStack[:len(p.elemStack)-1]
	p.nsStack = p.nsStack[:len(p.nsStack)-1]
	if len(p.elemStack) == 0 {
		p.closedRoot = true
	}
	return Event{
		Kind:  EventEnd,
		QName: top.qname,
		NS:    top.ns,
		Local: top.local,
	}, nil
}

// EventToJSON converts an Event to the exact JSONL object specified by #17 xml-stream events.
func EventToJSON(ev Event) *jsonx.Value {
	o := jsonx.ObjectVal()
	switch ev.Kind {
	case EventStart:
		o.ObjSet("type", jsonx.StringVal("start"))
		o.ObjSet("name", jsonx.StringVal(ev.QName))
		o.ObjSet("ns", jsonx.StringVal(ev.NS))
		o.ObjSet("local", jsonx.StringVal(ev.Local))
		aObj := jsonx.ObjectVal()
		for _, a := range ev.Attrs {
			aObj.ObjSet(a.QName, jsonx.StringVal(a.Value))
		}
		o.ObjSet("attrs", aObj)
	case EventEnd:
		o.ObjSet("type", jsonx.StringVal("end"))
		o.ObjSet("name", jsonx.StringVal(ev.QName))
		o.ObjSet("ns", jsonx.StringVal(ev.NS))
		o.ObjSet("local", jsonx.StringVal(ev.Local))
	case EventText:
		o.ObjSet("type", jsonx.StringVal("text"))
		o.ObjSet("value", jsonx.StringVal(ev.Value))
	case EventCDATA:
		o.ObjSet("type", jsonx.StringVal("cdata"))
		o.ObjSet("value", jsonx.StringVal(ev.Value))
	case EventComment:
		o.ObjSet("type", jsonx.StringVal("comment"))
		o.ObjSet("value", jsonx.StringVal(ev.Value))
	case EventPI:
		o.ObjSet("type", jsonx.StringVal("pi"))
		o.ObjSet("target", jsonx.StringVal(ev.Target))
		o.ObjSet("data", jsonx.StringVal(ev.Value))
	}
	return o
}

func writeC14NText(bw *coreio.BufWriter, s string) error {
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
		case '\r':
			esc = "&#xD;"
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

func writeC14NAttr(bw *coreio.BufWriter, s string) error {
	start := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '"':
			esc = "&quot;"
		case '\t':
			esc = "&#x9;"
		case '\n':
			esc = "&#xA;"
		case '\r':
			esc = "&#xD;"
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

// Canonicalize streams W3C Canonical XML 1.0 (without comments) from br to bw.
func Canonicalize(br *coreio.BufReader, bw *coreio.BufWriter, opts Options) error {
	p := NewPullParser(br, opts)
	for {
		ev, eof, err := p.NextEvent()
		if err != nil {
			return err
		}
		if eof {
			break
		}
		switch ev.Kind {
		case EventComment:
			// C14N without comments omits comments.
		case EventPI:
			if ev.OutsideRoot && !ev.BeforeRoot {
				if err := bw.WriteByte('\n'); err != nil {
					return err
				}
			}
			if err := bw.WriteString("<?" + ev.Target); err != nil {
				return err
			}
			if len(ev.Value) > 0 {
				if err := bw.WriteByte(' '); err != nil {
					return err
				}
				if err := bw.WriteString(ev.Value); err != nil {
					return err
				}
			}
			if err := bw.WriteString("?>"); err != nil {
				return err
			}
			if ev.OutsideRoot && ev.BeforeRoot {
				if err := bw.WriteByte('\n'); err != nil {
					return err
				}
			}
		case EventStart:
			if err := bw.WriteByte('<'); err != nil {
				return err
			}
			if err := bw.WriteString(ev.QName); err != nil {
				return err
			}
			// Canonical namespace declarations first, sorted by prefix (default xmlns first).
			for _, ns := range ev.CanonicalNS {
				if ns.Prefix == "" {
					if err := bw.WriteString(` xmlns="`); err != nil {
						return err
					}
				} else {
					if err := bw.WriteString(" xmlns:" + ns.Prefix + `="`); err != nil {
						return err
					}
				}
				if err := writeC14NAttr(bw, ns.URI); err != nil {
					return err
				}
				if err := bw.WriteByte('"'); err != nil {
					return err
				}
			}
			// Regular attributes sorted by (NS ASC, Local ASC).
			attrs := ev.Attrs
			sortx.SortStable(attrs, func(a, b Attr) int {
				if c := coreio.CompareStrings(a.NS, b.NS); c != 0 {
					return c
				}
				return coreio.CompareStrings(a.Local, b.Local)
			})
			for _, a := range attrs {
				if err := bw.WriteByte(' '); err != nil {
					return err
				}
				if err := bw.WriteString(a.QName); err != nil {
					return err
				}
				if err := bw.WriteString(`="`); err != nil {
					return err
				}
				if err := writeC14NAttr(bw, a.Value); err != nil {
					return err
				}
				if err := bw.WriteByte('"'); err != nil {
					return err
				}
			}
			if err := bw.WriteByte('>'); err != nil {
				return err
			}
		case EventEnd:
			if err := bw.WriteString("</" + ev.QName + ">"); err != nil {
				return err
			}
		case EventText, EventCDATA:
			if err := writeC14NText(bw, ev.Value); err != nil {
				return err
			}
		}
	}
	return bw.Flush()
}

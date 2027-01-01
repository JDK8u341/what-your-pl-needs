package config

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// tomlDoc maps dotted section names ("" for root) to key -> parsed value.
// Values are string, []string, int64, float64, or bool.
type tomlDoc map[string]map[string]any

func parseTOML(src string) (tomlDoc, error) {
	doc := tomlDoc{
		"": make(map[string]any),
	}
	section := ""

	// Strip UTF-8 BOM if present.
	src = strings.TrimPrefix(src, "\uFEFF")

	p := &tomlParser{src: src, line: 1}
	for {
		p.skipWSAndComments()
		if p.eof() {
			break
		}
		if p.peek() == '\n' {
			p.advance()
			continue
		}
		if p.peek() == '[' {
			sec, err := p.parseSectionHeader()
			if err != nil {
				return nil, err
			}
			section = sec
			if _, ok := doc[section]; !ok {
				doc[section] = make(map[string]any)
			}
			continue
		}

		keyParts, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		key := strings.Join(keyParts, ".")
		p.skipHorizontalWS()
		if p.eof() || p.peek() != '=' {
			return nil, p.errf("expected '=' after key %q", key)
		}
		p.advance() // consume '='
		p.skipHorizontalWS()

		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		p.skipHorizontalWS()
		if !p.eof() && p.peek() == '#' {
			p.skipLineComment()
		}
		if !p.eof() && p.peek() != '\n' {
			return nil, p.errf("unexpected trailing character %q after value for %q", p.peek(), key)
		}
		if !p.eof() && p.peek() == '\n' {
			p.advance()
		}

		// Handle dotted keys like a.b = "x" by routing into sub-table if needed.
		targetSec := section
		// A period inside a quoted key is data, not a table separator.
		leafKey := keyParts[len(keyParts)-1]
		if len(keyParts) > 1 {
			prefix := strings.Join(keyParts[:len(keyParts)-1], ".")
			if targetSec == "" {
				targetSec = prefix
			} else {
				targetSec = targetSec + "." + prefix
			}
			if _, ok := doc[targetSec]; !ok {
				doc[targetSec] = make(map[string]any)
			}
		}
		if _, dup := doc[targetSec][leafKey]; dup {
			return nil, p.errf("duplicate key %q in section [%s]", leafKey, targetSec)
		}
		doc[targetSec][leafKey] = val
	}
	return doc, nil
}

type tomlParser struct {
	src  string
	pos  int
	line int
}

func (p *tomlParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *tomlParser) peek() byte {
	return p.src[p.pos]
}

func (p *tomlParser) advance() byte {
	ch := p.src[p.pos]
	p.pos++
	if ch == '\n' {
		p.line++
	}
	return ch
}

func (p *tomlParser) errf(format string, args ...any) error {
	return fmt.Errorf("toml line %d: %s", p.line, fmt.Sprintf(format, args...))
}

func (p *tomlParser) skipHorizontalWS() {
	for !p.eof() {
		ch := p.peek()
		if ch == ' ' || ch == '\t' || ch == '\r' {
			p.advance()
		} else {
			break
		}
	}
}

func (p *tomlParser) skipLineComment() {
	for !p.eof() && p.peek() != '\n' {
		p.advance()
	}
}

func (p *tomlParser) skipWSAndComments() {
	for !p.eof() {
		ch := p.peek()
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			p.advance()
		} else if ch == '#' {
			p.skipLineComment()
		} else {
			break
		}
	}
}

func (p *tomlParser) parseSectionHeader() (string, error) {
	p.advance() // '['
	if !p.eof() && p.peek() == '[' {
		return "", p.errf("array of tables [[...]] is not supported in wypn.toml")
	}
	p.skipHorizontalWS()
	var parts []string
	for {
		part, err := p.parseSingleKey()
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
		p.skipHorizontalWS()
		if !p.eof() && p.peek() == '.' {
			p.advance()
			p.skipHorizontalWS()
			continue
		}
		break
	}
	if p.eof() || p.peek() != ']' {
		return "", p.errf("expected ']' to close section header")
	}
	p.advance() // ']'
	p.skipHorizontalWS()
	if !p.eof() && p.peek() == '#' {
		p.skipLineComment()
	}
	if !p.eof() && p.peek() != '\n' {
		return "", p.errf("unexpected character %q after section header", p.peek())
	}
	if !p.eof() {
		p.advance()
	}
	return strings.Join(parts, "."), nil
}

func (p *tomlParser) parseKey() ([]string, error) {
	var parts []string
	for {
		part, err := p.parseSingleKey()
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
		p.skipHorizontalWS()
		if !p.eof() && p.peek() == '.' {
			p.advance()
			p.skipHorizontalWS()
			continue
		}
		break
	}
	return parts, nil
}

func (p *tomlParser) parseSingleKey() (string, error) {
	if p.eof() {
		return "", p.errf("unexpected EOF expecting key")
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	default:
		start := p.pos
		for !p.eof() && isBareKeyChar(p.peek()) {
			p.advance()
		}
		if p.pos == start {
			return "", p.errf("invalid key start %q", p.peek())
		}
		return p.src[start:p.pos], nil
	}
}

func isBareKeyChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '-'
}

func (p *tomlParser) parseValue() (any, error) {
	if p.eof() {
		return nil, p.errf("unexpected EOF expecting value")
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	case '[':
		return p.parseArray()
	default:
		return p.parseScalar()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	p.advance() // opening '"'
	var b strings.Builder
	for !p.eof() {
		ch := p.advance()
		if ch == '"' {
			return b.String(), nil
		}
		if ch == '\n' || ch == '\r' {
			return "", p.errf("unterminated basic string")
		}
		if ch == '\\' {
			if p.eof() {
				return "", p.errf("unterminated escape sequence")
			}
			esc := p.advance()
			switch esc {
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				r, err := p.parseHexRune(4)
				if err != nil {
					return "", err
				}
				b.WriteRune(r)
			case 'U':
				r, err := p.parseHexRune(8)
				if err != nil {
					return "", err
				}
				b.WriteRune(r)
			default:
				return "", p.errf("unknown escape sequence \\%c", esc)
			}
			continue
		}
		b.WriteByte(ch)
	}
	return "", p.errf("unterminated basic string")
}

func (p *tomlParser) parseHexRune(n int) (rune, error) {
	if p.pos+n > len(p.src) {
		return 0, p.errf("truncated unicode escape")
	}
	hexStr := p.src[p.pos : p.pos+n]
	p.pos += n
	v, err := strconv.ParseUint(hexStr, 16, 32)
	if err != nil {
		return 0, p.errf("invalid unicode escape %q", hexStr)
	}
	r := rune(v)
	if !utf8.ValidRune(r) {
		return 0, p.errf("invalid unicode scalar U+%04X", v)
	}
	return r, nil
}

func (p *tomlParser) parseLiteralString() (string, error) {
	p.advance() // opening '\''
	start := p.pos
	for !p.eof() {
		ch := p.advance()
		if ch == '\'' {
			return p.src[start : p.pos-1], nil
		}
		if ch == '\n' || ch == '\r' {
			return "", p.errf("unterminated literal string")
		}
	}
	return "", p.errf("unterminated literal string")
}

func (p *tomlParser) parseArray() ([]any, error) {
	p.advance() // '['
	var items []any
	for {
		p.skipWSAndComments()
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		if p.peek() == ']' {
			p.advance()
			return items, nil
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, val)
		p.skipWSAndComments()
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		if p.peek() == ',' {
			p.advance()
			continue
		}
		if p.peek() == ']' {
			p.advance()
			return items, nil
		}
		return nil, p.errf("expected ',' or ']' in array, got %q", p.peek())
	}
}

func (p *tomlParser) parseScalar() (any, error) {
	start := p.pos
	for !p.eof() {
		ch := p.peek()
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '#' || ch == ',' || ch == ']' {
			break
		}
		p.advance()
	}
	raw := p.src[start:p.pos]
	if raw == "" {
		return nil, p.errf("empty value")
	}
	if raw == "true" {
		return true, nil
	}
	if raw == "false" {
		return false, nil
	}
	cleaned := strings.ReplaceAll(raw, "_", "")
	if strings.ContainsAny(cleaned, ".eE") {
		f, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			return nil, p.errf("invalid float value %q", raw)
		}
		return f, nil
	}
	i, err := strconv.ParseInt(cleaned, 0, 64)
	if err != nil {
		return nil, p.errf("invalid value %q", raw)
	}
	return i, nil
}

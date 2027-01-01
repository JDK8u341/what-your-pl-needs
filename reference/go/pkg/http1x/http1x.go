package http1x

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
)

const (
	DefaultMaxHeaderBytes = 64 * 1024
	DefaultReadTimeout    = 5000 * time.Millisecond
)

var (
	ErrHeaderTooLarge = errors.New("http1x: header exceeds maximum size")
	ErrHeaderTimeout  = errors.New("http1x: header read timed out")
)

func init() {
	_ = clispec.FlagSpec{}
	_ = logx.LevelInfo
}

// Header is a single HTTP/1.1 header name/value pair.
type Header struct {
	Name  string
	Value string
}

// Request represents a parsed HTTP/1.1 request.
type Request struct {
	Method        string
	Target        string
	Path          string
	RawQuery      string
	Proto         string
	Headers       []Header
	ContentLength int64 // -1 if absent, >= 0 if Content-Length present
	Chunked       bool
	KeepAlive     bool
	RemoteAddr    string
	Body          []byte
	BodyReader    io.Reader
}

// HasHeader reports whether any header matches name (ASCII case-insensitive).
func (r *Request) HasHeader(name string) bool {
	low := coreio.ToLowerASCII(name)
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			return true
		}
	}
	return false
}

// GetHeader returns the first header value matching name (ASCII case-insensitive).
func (r *Request) GetHeader(name string) (string, bool) {
	low := coreio.ToLowerASCII(name)
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			return h.Value, true
		}
	}
	return "", false
}

// AllHeaders returns all header values matching name (ASCII case-insensitive) in wire order.
func (r *Request) AllHeaders(name string) []string {
	low := coreio.ToLowerASCII(name)
	var out []string
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			out = append(out, h.Value)
		}
	}
	return out
}

// ResponseHead represents a parsed HTTP/1.x response status line and headers.
type ResponseHead struct {
	Proto           string
	StatusCode      int
	Reason          string
	Headers         []Header
	ContentLength   int64 // -1 if absent
	Chunked         bool
	ConnectionClose bool
}

// GetHeader returns the first header value matching name (ASCII case-insensitive).
func (r *ResponseHead) GetHeader(name string) (string, bool) {
	low := coreio.ToLowerASCII(name)
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			return h.Value, true
		}
	}
	return "", false
}

// AllHeaders returns all header values matching name (ASCII case-insensitive).
func (r *ResponseHead) AllHeaders(name string) []string {
	low := coreio.ToLowerASCII(name)
	var out []string
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			out = append(out, h.Value)
		}
	}
	return out
}

// HasHeader reports whether name is present in response headers.
func (r *ResponseHead) HasHeader(name string) bool {
	_, ok := r.GetHeader(name)
	return ok
}

// ConnBuffer wraps a net.Conn with a reusable read buffer for incremental header,
// body, pipelined request, and hijack reading without losing buffered bytes.
type ConnBuffer struct {
	Conn net.Conn
	buf  []byte
	off  int
	end  int
}

// NewConnBuffer creates a ConnBuffer over c.
func NewConnBuffer(c net.Conn) *ConnBuffer {
	return &ConnBuffer{
		Conn: c,
		buf:  make([]byte, 8192),
	}
}

// Buffered returns the currently buffered unread byte slice.
func (cb *ConnBuffer) Buffered() int {
	return cb.end - cb.off
}

// Read implements io.Reader, draining buffered bytes before reading from Conn.
func (cb *ConnBuffer) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if cb.off < cb.end {
		n := copy(p, cb.buf[cb.off:cb.end])
		cb.off += n
		return n, nil
	}
	return cb.Conn.Read(p)
}

// ReadByte reads a single byte from buffer or underlying Conn.
func (cb *ConnBuffer) ReadByte() (byte, error) {
	if cb.off < cb.end {
		b := cb.buf[cb.off]
		cb.off++
		return b, nil
	}
	cb.off = 0
	cb.end = 0
	n, err := cb.Conn.Read(cb.buf)
	if n > 0 {
		cb.end = n
		b := cb.buf[0]
		cb.off = 1
		return b, nil
	}
	if err == nil {
		return 0, io.EOF
	}
	return 0, err
}

// ReadLineCRLF reads a CRLF-terminated line (stripping "\r\n") up to maxLen bytes.
func (cb *ConnBuffer) ReadLineCRLF(maxLen int) (string, error) {
	var line []byte
	for {
		b, err := cb.ReadByte()
		if err != nil {
			return "", err
		}
		line = append(line, b)
		if len(line) > maxLen {
			return "", errors.New("http1x: line exceeds maximum length")
		}
		if b == '\n' {
			if len(line) < 2 || line[len(line)-2] != '\r' {
				return "", errors.New("http1x: bare LF without CR")
			}
			return string(line[:len(line)-2]), nil
		}
	}
}

func (cb *ConnBuffer) compact() {
	if cb.off == 0 {
		return
	}
	if cb.off < cb.end {
		n := copy(cb.buf, cb.buf[cb.off:cb.end])
		cb.off = 0
		cb.end = n
	} else {
		cb.off = 0
		cb.end = 0
	}
}

// ReadHead reads up to the "\r\n\r\n" header terminator while preserving any pipelined/body bytes.
func (cb *ConnBuffer) ReadHead(maxHeaderBytes int, timeout time.Duration) (head []byte, hasBytes bool, isEOF bool, timedOut bool, err error) {
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = DefaultMaxHeaderBytes
	}
	if timeout > 0 {
		_ = cb.Conn.SetReadDeadline(time.Now().Add(timeout))
		defer func() { _ = cb.Conn.SetReadDeadline(time.Time{}) }()
	}

	for {
		unread := cb.buf[cb.off:cb.end]
		if len(unread) > 0 {
			hasBytes = true
		}
		// Check for "\r\n\r\n"
		if idx := bytes.Index(unread, []byte("\r\n\r\n")); idx >= 0 {
			if idx > maxHeaderBytes {
				return nil, true, false, false, ErrHeaderTooLarge
			}
			head = append([]byte(nil), unread[:idx+2]...)
			cb.off += idx + 4
			return head, true, false, false, nil
		}
		// Detect bare "\n\n" early so malformed clients fail fast instead of stalling
		if idx := bytes.Index(unread, []byte("\n\n")); idx >= 0 {
			return nil, true, false, false, errors.New("http1x: bare LF header terminator")
		}
		if len(unread) > maxHeaderBytes {
			return nil, true, false, false, ErrHeaderTooLarge
		}

		cb.compact()
		if cb.end == len(cb.buf) {
			newCap := len(cb.buf) * 2
			if newCap > maxHeaderBytes+4096 {
				newCap = maxHeaderBytes + 4096
			}
			if newCap <= len(cb.buf) {
				return nil, true, false, false, ErrHeaderTooLarge
			}
			nb := make([]byte, newCap)
			copy(nb, cb.buf[:cb.end])
			cb.buf = nb
		}
		n, rerr := cb.Conn.Read(cb.buf[cb.end:])
		if n > 0 {
			cb.end += n
			hasBytes = true
		}
		if rerr != nil {
			if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
				return nil, hasBytes, false, true, ErrHeaderTimeout
			}
			if rerr == io.EOF {
				return nil, hasBytes, true, false, io.EOF
			}
			return nil, hasBytes, false, false, rerr
		}
	}
}

func isTokenChar(b byte) bool {
	if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func isValidToken(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

func splitHeaderLinesStrict(head []byte) ([]string, error) {
	var lines []string
	pos := 0
	for pos < len(head) {
		rel := bytes.IndexByte(head[pos:], '\n')
		if rel < 0 {
			return nil, errors.New("http1x: header missing CRLF")
		}
		lineEnd := pos + rel
		if lineEnd == pos || head[lineEnd-1] != '\r' {
			return nil, errors.New("http1x: bare LF in header")
		}
		line := head[pos : lineEnd-1]
		if bytes.IndexByte(line, '\r') >= 0 || bytes.IndexByte(line, 0) >= 0 {
			return nil, errors.New("http1x: invalid CR or NUL in header")
		}
		lines = append(lines, string(line))
		pos = lineEnd + 1
	}
	return lines, nil
}

func parseHeaderLines(lines []string) ([]Header, error) {
	headers := make([]Header, 0, len(lines))
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			return nil, errors.New("http1x: obsolete line folding rejected")
		}
		colon := coreio.IndexByteString(line, ':')
		if colon <= 0 {
			return nil, errors.New("http1x: malformed header line")
		}
		name := line[:colon]
		if !isValidToken(name) {
			return nil, errors.New("http1x: invalid header field name")
		}
		val := coreio.TrimASCIISpace(line[colon+1:])
		headers = append(headers, Header{Name: name, Value: val})
	}
	return headers, nil
}

// ParseRequestHead strictly parses an HTTP/1.x request head and enforces RFC 9112 §6.3 smuggling guards.
func ParseRequestHead(head []byte) (*Request, error) {
	lines, err := splitHeaderLinesStrict(head)
	if err != nil || len(lines) == 0 {
		return nil, errors.New("http1x: malformed request head")
	}
	reqLine := lines[0]
	sp1 := coreio.IndexByteString(reqLine, ' ')
	if sp1 <= 0 {
		return nil, errors.New("http1x: invalid request line")
	}
	method := reqLine[:sp1]
	if !isValidToken(method) {
		return nil, errors.New("http1x: invalid HTTP method")
	}
	rest := reqLine[sp1+1:]
	sp2 := coreio.IndexByteString(rest, ' ')
	if sp2 <= 0 {
		return nil, errors.New("http1x: invalid request line")
	}
	target := rest[:sp2]
	proto := rest[sp2+1:]
	if coreio.IndexByteString(proto, ' ') >= 0 || (proto != "HTTP/1.1" && proto != "HTTP/1.0") {
		return nil, errors.New("http1x: invalid or unsupported HTTP version")
	}
	for i := 0; i < len(target); i++ {
		if target[i] <= 0x20 || target[i] == 0x7F {
			return nil, errors.New("http1x: invalid byte in request target")
		}
	}

	headers, err := parseHeaderLines(lines[1:])
	if err != nil {
		return nil, err
	}

	req := &Request{
		Method:        method,
		Target:        target,
		Proto:         proto,
		Headers:       headers,
		ContentLength: -1,
	}

	// Extract Path and RawQuery from Target
	if qm := coreio.IndexByteString(target, '?'); qm >= 0 {
		req.Path = target[:qm]
		req.RawQuery = target[qm+1:]
	} else {
		req.Path = target
	}

	if proto == "HTTP/1.1" {
		hosts := req.AllHeaders("Host")
		if len(hosts) != 1 || hosts[0] == "" {
			return nil, errors.New("http1x: HTTP/1.1 requires exactly one non-empty Host header")
		}
	}

	// Smuggling checks: Transfer-Encoding vs Content-Length
	teVals := req.AllHeaders("Transfer-Encoding")
	clVals := req.AllHeaders("Content-Length")
	if len(teVals) > 0 && len(clVals) > 0 {
		return nil, errors.New("http1x: request smuggling CL+TE rejected")
	}
	if len(teVals) > 0 {
		if len(teVals) > 1 || coreio.ToLowerASCII(coreio.TrimASCIISpace(teVals[0])) != "chunked" {
			return nil, errors.New("http1x: unsupported Transfer-Encoding")
		}
		req.Chunked = true
	}
	if len(clVals) > 0 {
		var firstCL uint64
		for i, rawCL := range clVals {
			v, ok := coreio.ParseUint64(coreio.TrimASCIISpace(rawCL))
			if !ok || v > (1<<62) {
				return nil, errors.New("http1x: invalid Content-Length")
			}
			if i == 0 {
				firstCL = v
			} else if v != firstCL {
				return nil, errors.New("http1x: conflicting Content-Length headers")
			}
		}
		req.ContentLength = int64(firstCL)
	}

	// Connection persistence
	connVals := req.AllHeaders("Connection")
	hasClose := false
	hasKeepAlive := false
	for _, cv := range connVals {
		for _, tok := range splitCommaTokens(cv) {
			switch coreio.ToLowerASCII(tok) {
			case "close":
				hasClose = true
			case "keep-alive":
				hasKeepAlive = true
			}
		}
	}
	if proto == "HTTP/1.1" {
		req.KeepAlive = !hasClose
	} else {
		req.KeepAlive = hasKeepAlive && !hasClose
	}

	return req, nil
}

// ParseResponseHead parses an HTTP/1.x response status line and headers.
func ParseResponseHead(head []byte) (*ResponseHead, error) {
	lines, err := splitHeaderLinesStrict(head)
	if err != nil || len(lines) == 0 {
		return nil, errors.New("http1x: malformed response head")
	}
	statusLine := lines[0]
	sp1 := coreio.IndexByteString(statusLine, ' ')
	if sp1 <= 0 {
		return nil, errors.New("http1x: invalid status line")
	}
	proto := statusLine[:sp1]
	if proto != "HTTP/1.1" && proto != "HTTP/1.0" {
		return nil, errors.New("http1x: unsupported response HTTP version")
	}
	rest := statusLine[sp1+1:]
	var codeStr, reason string
	if sp2 := coreio.IndexByteString(rest, ' '); sp2 >= 0 {
		codeStr = rest[:sp2]
		reason = rest[sp2+1:]
	} else {
		codeStr = rest
	}
	if len(codeStr) != 3 {
		return nil, errors.New("http1x: invalid status code")
	}
	code, ok := coreio.ParseUint64(codeStr)
	if !ok || code < 100 || code > 999 {
		return nil, errors.New("http1x: invalid status code")
	}

	headers, err := parseHeaderLines(lines[1:])
	if err != nil {
		return nil, err
	}

	rh := &ResponseHead{
		Proto:         proto,
		StatusCode:    int(code),
		Reason:        reason,
		Headers:       headers,
		ContentLength: -1,
	}
	if teVals := rh.AllHeaders("Transfer-Encoding"); len(teVals) > 0 {
		for _, v := range teVals {
			if strings.Contains(coreio.ToLowerASCII(v), "chunked") {
				rh.Chunked = true
			}
		}
	}
	if !rh.Chunked {
		if clVals := rh.AllHeaders("Content-Length"); len(clVals) > 0 {
			var first uint64
			for i, raw := range clVals {
				v, ok := coreio.ParseUint64(coreio.TrimASCIISpace(raw))
				if !ok {
					return nil, errors.New("http1x: invalid response Content-Length")
				}
				if i == 0 {
					first = v
				} else if v != first {
					return nil, errors.New("http1x: conflicting response Content-Length")
				}
			}
			rh.ContentLength = int64(first)
		}
	}

	hasClose := false
	hasKeepAlive := false
	for _, cv := range rh.AllHeaders("Connection") {
		for _, tok := range splitCommaTokens(cv) {
			switch coreio.ToLowerASCII(tok) {
			case "close":
				hasClose = true
			case "keep-alive":
				hasKeepAlive = true
			}
		}
	}
	if proto == "HTTP/1.1" {
		rh.ConnectionClose = hasClose
	} else {
		rh.ConnectionClose = !hasKeepAlive || hasClose
	}
	return rh, nil
}

func splitCommaTokens(s string) []string {
	var out []string
	pos := 0
	for pos <= len(s) {
		rel := coreio.IndexByteString(s[pos:], ',')
		var part string
		done := false
		if rel < 0 {
			part = s[pos:]
			done = true
		} else {
			part = s[pos : pos+rel]
			pos += rel + 1
		}
		part = coreio.TrimASCIISpace(part)
		if part != "" {
			out = append(out, part)
		}
		if done {
			break
		}
	}
	return out
}

func parseHexUint64(s string) (uint64, bool) {
	if len(s) == 0 {
		return 0, false
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, false
		}
		if v > (^uint64(0)>>4) {
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

func readLineCRLFGeneric(r io.Reader, maxLen int) (string, error) {
	if cb, ok := r.(*ConnBuffer); ok {
		return cb.ReadLineCRLF(maxLen)
	}
	var line []byte
	var b [1]byte
	for {
		n, err := r.Read(b[:])
		if n > 0 {
			line = append(line, b[0])
			if len(line) > maxLen {
				return "", errors.New("http1x: chunk line too long")
			}
			if b[0] == '\n' {
				if len(line) < 2 || line[len(line)-2] != '\r' {
					return "", errors.New("http1x: bare LF in chunked stream")
				}
				return string(line[:len(line)-2]), nil
			}
		}
		if err != nil {
			return "", err
		}
	}
}

// ChunkedReader incrementally decodes RFC 9112 chunked transfer encoding in constant memory.
type ChunkedReader struct {
	r        io.Reader
	rem      int64
	done     bool
	err      error
	trailers []Header
}

// NewChunkedReader wraps r to decode HTTP/1.1 chunked framing incrementally.
func NewChunkedReader(r io.Reader) *ChunkedReader {
	return &ChunkedReader{r: r}
}

// Trailers returns any parsed trailing headers after Read reaches io.EOF.
func (cr *ChunkedReader) Trailers() []Header {
	return cr.trailers
}

func (cr *ChunkedReader) Read(p []byte) (int, error) {
	if cr.err != nil {
		return 0, cr.err
	}
	if cr.done {
		return 0, io.EOF
	}
	for cr.rem == 0 {
		line, err := readLineCRLFGeneric(cr.r, 8192)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			cr.err = err
			return 0, err
		}
		if semi := coreio.IndexByteString(line, ';'); semi >= 0 {
			line = line[:semi]
		}
		line = coreio.TrimASCIISpace(line)
		sz, ok := parseHexUint64(line)
		if !ok || sz > (1<<62) {
			cr.err = errors.New("http1x: invalid chunk size")
			return 0, cr.err
		}
		if sz == 0 {
			// Read trailers until empty line
			var trailerLines []string
			for {
				tl, terr := readLineCRLFGeneric(cr.r, 16384)
				if terr != nil {
					if terr == io.EOF {
						terr = io.ErrUnexpectedEOF
					}
					cr.err = terr
					return 0, terr
				}
				if tl == "" {
					break
				}
				trailerLines = append(trailerLines, tl)
			}
			if len(trailerLines) > 0 {
				trs, perr := parseHeaderLines(trailerLines)
				if perr != nil {
					cr.err = perr
					return 0, perr
				}
				cr.trailers = trs
			}
			cr.done = true
			return 0, io.EOF
		}
		cr.rem = int64(sz)
	}

	want := len(p)
	if int64(want) > cr.rem {
		want = int(cr.rem)
	}
	n, err := cr.r.Read(p[:want])
	if n > 0 {
		cr.rem -= int64(n)
		if cr.rem == 0 {
			// Must consume trailing "\r\n" immediately after chunk data
			var crlf [2]byte
			if _, rerr := io.ReadFull(cr.r, crlf[:]); rerr != nil {
				cr.err = errors.New("http1x: missing CRLF after chunk payload")
				return n, cr.err
			}
			if crlf[0] != '\r' || crlf[1] != '\n' {
				cr.err = errors.New("http1x: invalid CRLF after chunk payload")
				return n, cr.err
			}
		}
		return n, nil
	}
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		cr.err = err
		return 0, err
	}
	return 0, nil
}

// ReadChunkedBody reads a complete chunked body and its trailers into memory up to maxBytes.
func ReadChunkedBody(r io.Reader, maxBytes int64) ([]byte, []Header, error) {
	cr := NewChunkedReader(r)
	var out []byte
	var buf [32 * 1024]byte
	for {
		n, err := cr.Read(buf[:])
		if n > 0 {
			if maxBytes > 0 && int64(len(out))+int64(n) > maxBytes {
				return nil, nil, errors.New("http1x: chunked body exceeds maximum")
			}
			out = append(out, buf[:n]...)
		}
		if err == io.EOF {
			return out, cr.Trailers(), nil
		}
		if err != nil {
			return nil, nil, err
		}
	}
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func formatHexUint(v uint64) string {
	if v == 0 {
		return "0"
	}
	var tmp [16]byte
	i := 16
	for v > 0 {
		i--
		tmp[i] = hexDigitsLower[v&0xF]
		v >>= 4
	}
	return string(tmp[i:])
}

var hexDigitsLower = "0123456789abcdef"

// WriteChunk writes a single HTTP/1.1 chunk frame.
func WriteChunk(w io.Writer, p []byte) error {
	if len(p) == 0 {
		return nil
	}
	hdr := formatHexUint(uint64(len(p))) + "\r\n"
	if err := writeAll(w, []byte(hdr)); err != nil {
		return err
	}
	if err := writeAll(w, p); err != nil {
		return err
	}
	return writeAll(w, []byte("\r\n"))
}

// WriteChunkedEnd writes the terminal 0-length chunk and optional trailers.
func WriteChunkedEnd(w io.Writer, trailers []Header) error {
	var b bytes.Buffer
	b.WriteString("0\r\n")
	for _, t := range trailers {
		b.WriteString(t.Name)
		b.WriteString(": ")
		b.WriteString(t.Value)
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return writeAll(w, b.Bytes())
}

// WriteChunkedBody streams r to w using HTTP/1.1 chunked framing.
func WriteChunkedBody(w io.Writer, r io.Reader) error {
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if werr := WriteChunk(w, buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return WriteChunkedEnd(w, nil)
}

// ReasonPhrase returns the standard HTTP/1.1 reason phrase for status code.
func ReasonPhrase(code int) string {
	switch code {
	case 101:
		return "Switching Protocols"
	case 200:
		return "OK"
	case 204:
		return "No Content"
	case 206:
		return "Partial Content"
	case 301:
		return "Moved Permanently"
	case 302:
		return "Found"
	case 303:
		return "See Other"
	case 304:
		return "Not Modified"
	case 307:
		return "Temporary Redirect"
	case 308:
		return "Permanent Redirect"
	case 400:
		return "Bad Request"
	case 403:
		return "Forbidden"
	case 404:
		return "Not Found"
	case 405:
		return "Method Not Allowed"
	case 408:
		return "Request Timeout"
	case 413:
		return "Payload Too Large"
	case 416:
		return "Range Not Satisfiable"
	case 500:
		return "Internal Server Error"
	case 501:
		return "Not Implemented"
	case 502:
		return "Bad Gateway"
	case 503:
		return "Service Unavailable"
	case 504:
		return "Gateway Timeout"
	default:
		return "OK"
	}
}

// WriteRequestHead writes an HTTP/1.1 request line and headers.
func WriteRequestHead(w io.Writer, method, target, host string, headers []Header, bodyLen int64, chunked bool) error {
	var b bytes.Buffer
	b.WriteString(method)
	b.WriteByte(' ')
	b.WriteString(target)
	b.WriteString(" HTTP/1.1\r\n")
	hasHost := false
	hasCL := false
	hasTE := false
	for _, h := range headers {
		low := coreio.ToLowerASCII(h.Name)
		if low == "host" {
			hasHost = true
		} else if low == "content-length" {
			hasCL = true
		} else if low == "transfer-encoding" {
			hasTE = true
		}
		b.WriteString(h.Name)
		b.WriteString(": ")
		b.WriteString(h.Value)
		b.WriteString("\r\n")
	}
	if !hasHost && host != "" {
		b.WriteString("Host: ")
		b.WriteString(host)
		b.WriteString("\r\n")
	}
	if chunked && !hasTE {
		b.WriteString("Transfer-Encoding: chunked\r\n")
	} else if !chunked && bodyLen >= 0 && !hasCL {
		b.WriteString("Content-Length: ")
		b.WriteString(coreio.FormatIntDecimal(bodyLen))
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return writeAll(w, b.Bytes())
}

// WriteResponseHead writes an HTTP/1.1 status line and headers.
func WriteResponseHead(w io.Writer, status int, reason string, headers []Header, bodyLen int64, chunked bool) error {
	if reason == "" {
		reason = ReasonPhrase(status)
	}
	var b bytes.Buffer
	b.WriteString("HTTP/1.1 ")
	b.WriteString(coreio.FormatIntDecimal(int64(status)))
	b.WriteByte(' ')
	b.WriteString(reason)
	b.WriteString("\r\n")
	hasCL := false
	hasTE := false
	for _, h := range headers {
		low := coreio.ToLowerASCII(h.Name)
		if low == "content-length" {
			hasCL = true
		} else if low == "transfer-encoding" {
			hasTE = true
		}
		b.WriteString(h.Name)
		b.WriteString(": ")
		b.WriteString(h.Value)
		b.WriteString("\r\n")
	}
	if chunked && !hasTE {
		b.WriteString("Transfer-Encoding: chunked\r\n")
	} else if !chunked && bodyLen >= 0 && !hasCL {
		b.WriteString("Content-Length: ")
		b.WriteString(coreio.FormatIntDecimal(bodyLen))
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return writeAll(w, b.Bytes())
}

// Response represents a buffered or simple HTTP/1.1 response returned by Handler.
type Response struct {
	StatusCode int
	Reason     string
	Headers    []Header
	Body       []byte
	ForceClose bool
}

// SetHeader sets or replaces a header (case-insensitive).
func (r *Response) SetHeader(name, value string) {
	low := coreio.ToLowerASCII(name)
	for i := range r.Headers {
		if coreio.ToLowerASCII(r.Headers[i].Name) == low {
			r.Headers[i].Value = value
			return
		}
	}
	r.Headers = append(r.Headers, Header{Name: name, Value: value})
}

// ResponseWriter enables handlers to write buffered responses, stream chunked responses,
// or hijack the underlying connection/buffer (for WebSocket/L7 proxy).
type ResponseWriter struct {
	cb          *ConnBuffer
	req         *Request
	wroteHead   bool
	chunked     bool
	hijacked    bool
	forceClose  bool
	status      int
	headers     []Header
	serverClose *atomic.Bool
}

// Header returns and sets response headers before WriteHeader/Write.
func (w *ResponseWriter) SetHeader(name, value string) {
	low := coreio.ToLowerASCII(name)
	for i := range w.headers {
		if coreio.ToLowerASCII(w.headers[i].Name) == low {
			w.headers[i].Value = value
			return
		}
	}
	w.headers = append(w.headers, Header{Name: name, Value: value})
}

// AddHeader appends a header line.
func (w *ResponseWriter) AddHeader(name, value string) {
	w.headers = append(w.headers, Header{Name: name, Value: value})
}

// WriteSimple writes a complete fixed-length response in one step.
func (w *ResponseWriter) WriteSimple(status int, body []byte) error {
	if w.wroteHead || w.hijacked {
		return errors.New("http1x: response already started or hijacked")
	}
	w.wroteHead = true
	w.status = status
	keepAlive := w.req.KeepAlive && !w.forceClose && (w.serverClose == nil || !w.serverClose.Load())
	if keepAlive {
		w.SetHeader("Connection", "keep-alive")
	} else {
		w.SetHeader("Connection", "close")
		w.forceClose = true
	}
	bodyLen := int64(len(body))
	if status == 304 || status == 204 {
		bodyLen = -1
		if status == 204 {
			bodyLen = -1
		}
	}
	if err := WriteResponseHead(w.cb.Conn, status, "", w.headers, bodyLen, false); err != nil {
		w.forceClose = true
		return err
	}
	if w.req.Method != "HEAD" && status != 304 && status != 204 && len(body) > 0 {
		if err := writeAll(w.cb.Conn, body); err != nil {
			w.forceClose = true
			return err
		}
	}
	return nil
}

// WriteStreamHead starts a streaming response (either fixed ContentLength >= 0 or chunked when < 0).
func (w *ResponseWriter) WriteStreamHead(status int, contentLength int64) error {
	if w.wroteHead || w.hijacked {
		return errors.New("http1x: response already started or hijacked")
	}
	w.wroteHead = true
	w.status = status
	keepAlive := w.req.KeepAlive && !w.forceClose && (w.serverClose == nil || !w.serverClose.Load())
	if keepAlive {
		w.SetHeader("Connection", "keep-alive")
	} else {
		w.SetHeader("Connection", "close")
		w.forceClose = true
	}
	w.chunked = contentLength < 0 && status != 304 && status != 204
	if status == 304 || status == 204 {
		contentLength = -1
	}
	return WriteResponseHead(w.cb.Conn, status, "", w.headers, contentLength, w.chunked)
}

// WriteStreamChunk writes bytes to an already-started streaming response.
func (w *ResponseWriter) WriteStreamChunk(p []byte) error {
	if !w.wroteHead || w.hijacked {
		return errors.New("http1x: stream not started")
	}
	if w.req.Method == "HEAD" || len(p) == 0 {
		return nil
	}
	if w.chunked {
		return WriteChunk(w.cb.Conn, p)
	}
	return writeAll(w.cb.Conn, p)
}

// FinishStream finishes a chunked stream if active.
func (w *ResponseWriter) FinishStream() error {
	if w.chunked && !w.hijacked {
		return WriteChunkedEnd(w.cb.Conn, nil)
	}
	return nil
}

// Hijack detaches the connection and ConnBuffer from the HTTP server loop.
func (w *ResponseWriter) Hijack() (net.Conn, *ConnBuffer, error) {
	if w.hijacked {
		return nil, nil, errors.New("http1x: already hijacked")
	}
	w.hijacked = true
	w.forceClose = true
	return w.cb.Conn, w.cb, nil
}

// Handler handles a single HTTP/1.1 request.
type Handler interface {
	ServeHTTP(w *ResponseWriter, r *Request)
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(w *ResponseWriter, r *Request)

func (f HandlerFunc) ServeHTTP(w *ResponseWriter, r *Request) { f(w, r) }

// ServerConfig configures an http1x.Server.
type ServerConfig struct {
	MaxHeaderBytes int
	MaxBodyBytes   int64
	ReadTimeout    time.Duration
	StreamBody     bool // if true, request body is NOT buffered into r.Body; handler reads r.BodyReader
}

// Server is a concurrent RFC 9112 HTTP/1.1 server.
type Server struct {
	cfg       ServerConfig
	handler   Handler
	lnMu      sync.Mutex
	ln        net.Listener
	closing   atomic.Bool
	wg        sync.WaitGroup
	connMu    sync.Mutex
	active    []net.Conn
	closeOnce sync.Once
}

// NewServer creates an HTTP/1.1 Server with handler and config.
func NewServer(handler Handler, cfg ServerConfig) *Server {
	if cfg.MaxHeaderBytes <= 0 {
		cfg.MaxHeaderBytes = DefaultMaxHeaderBytes
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = DefaultReadTimeout
	}
	return &Server{
		cfg:     cfg,
		handler: handler,
	}
}

func (s *Server) trackConn(c net.Conn) {
	s.connMu.Lock()
	s.active = append(s.active, c)
	s.connMu.Unlock()
}

func (s *Server) untrackConn(c net.Conn) {
	s.connMu.Lock()
	for i, ac := range s.active {
		if ac == c {
			last := len(s.active) - 1
			s.active[i] = s.active[last]
			s.active[last] = nil
			s.active = s.active[:last]
			break
		}
	}
	s.connMu.Unlock()
}

// Serve accepts connections on ln until Shutdown is called.
func (s *Server) Serve(ln net.Listener) error {
	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()

	for {
		c, err := ln.Accept()
		if err != nil {
			if s.closing.Load() {
				return nil
			}
			return err
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		s.trackConn(c)
		s.wg.Add(1)
		go s.serveConn(c)
	}
}

// Shutdown stops accepting new connections, drains active requests briefly, and closes sockets.
func (s *Server) Shutdown(grace time.Duration) {
	s.closeOnce.Do(func() {
		s.closing.Store(true)
		s.lnMu.Lock()
		ln := s.ln
		s.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}

		if grace <= 0 {
			grace = 1500 * time.Millisecond
		}
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(grace):
			s.connMu.Lock()
			conns := append([]net.Conn(nil), s.active...)
			s.connMu.Unlock()
			for _, c := range conns {
				_ = c.Close()
			}
			<-done
		}
	})
}

func write400AndClose(c net.Conn, status int, msg string) {
	if status == 0 {
		status = 400
	}
	_ = WriteResponseHead(c, status, "", []Header{
		{Name: "Connection", Value: "close"},
		{Name: "Content-Type", Value: "text/plain"},
	}, int64(len(msg)), false)
	if len(msg) > 0 {
		_ = writeAll(c, []byte(msg))
	}
}

func (s *Server) serveConn(c net.Conn) {
	defer s.wg.Done()
	hijacked := false
	defer func() {
		s.untrackConn(c)
		if !hijacked {
			_ = c.Close()
		}
	}()

	cb := NewConnBuffer(c)

	for {
		if s.closing.Load() {
			return
		}
		head, hasBytes, isEOF, timedOut, err := cb.ReadHead(s.cfg.MaxHeaderBytes, s.cfg.ReadTimeout)
		if err != nil {
			if isEOF && !hasBytes {
				return
			}
			if timedOut {
				if hasBytes {
					write400AndClose(c, 408, "Request Timeout\n")
				}
				return
			}
			if err == ErrHeaderTooLarge {
				write400AndClose(c, 400, "Header Too Large\n")
				return
			}
			if hasBytes {
				write400AndClose(c, 400, "Bad Request\n")
			}
			return
		}

		req, err := ParseRequestHead(head)
		if err != nil {
			write400AndClose(c, 400, "Bad Request: "+err.Error()+"\n")
			return
		}
		req.RemoteAddr = c.RemoteAddr().String()

		if s.cfg.ReadTimeout > 0 {
			_ = c.SetReadDeadline(time.Now().Add(s.cfg.ReadTimeout))
		}

		var bodyReader io.Reader
		if req.Chunked {
			bodyReader = NewChunkedReader(cb)
		} else if req.ContentLength > 0 {
			bodyReader = io.LimitReader(cb, req.ContentLength)
		} else {
			bodyReader = bytes.NewReader(nil)
		}

		if s.cfg.StreamBody {
			req.BodyReader = bodyReader
		} else {
			if req.Chunked {
				b, _, berr := ReadChunkedBody(cb, s.cfg.MaxBodyBytes)
				if berr != nil {
					write400AndClose(c, 400, "Malformed Chunked Body\n")
					return
				}
				req.Body = b
			} else if req.ContentLength > 0 {
				if s.cfg.MaxBodyBytes > 0 && req.ContentLength > s.cfg.MaxBodyBytes {
					write400AndClose(c, 413, "Payload Too Large\n")
					return
				}
				b := make([]byte, req.ContentLength)
				if _, berr := io.ReadFull(cb, b); berr != nil {
					write400AndClose(c, 400, "Truncated Request Body\n")
					return
				}
				req.Body = b
			}
			req.BodyReader = bytes.NewReader(req.Body)
		}
		_ = c.SetReadDeadline(time.Time{})

		rw := &ResponseWriter{
			cb:          cb,
			req:         req,
			serverClose: &s.closing,
		}
		s.handler.ServeHTTP(rw, req)
		if rw.hijacked {
			hijacked = true
			return
		}
		if rw.forceClose || !req.KeepAlive || s.closing.Load() {
			return
		}
	}
}

func parseByteRange(hdr string, total int64) (start, end int64, ok bool) {
	hdr = coreio.TrimASCIISpace(hdr)
	if !strings.HasPrefix(coreio.ToLowerASCII(hdr), "bytes=") {
		return 0, 0, false
	}
	spec := coreio.TrimASCIISpace(hdr[6:])
	if coreio.IndexByteString(spec, ',') >= 0 {
		return 0, 0, false
	}
	dash := coreio.IndexByteString(spec, '-')
	if dash < 0 {
		return 0, 0, false
	}
	left := coreio.TrimASCIISpace(spec[:dash])
	right := coreio.TrimASCIISpace(spec[dash+1:])
	if total <= 0 {
		return 0, 0, false
	}
	if left == "" {
		// Suffix range: bytes=-N
		suf, pok := coreio.ParseUint64(right)
		if !pok || suf == 0 {
			return 0, 0, false
		}
		if int64(suf) >= total {
			return 0, total - 1, true
		}
		return total - int64(suf), total - 1, true
	}
	sVal, pok := coreio.ParseUint64(left)
	if !pok || int64(sVal) >= total {
		return 0, 0, false
	}
	start = int64(sVal)
	if right == "" {
		return start, total - 1, true
	}
	eVal, pok := coreio.ParseUint64(right)
	if !pok || int64(eVal) < start {
		return 0, 0, false
	}
	end = int64(eVal)
	if end >= total {
		end = total - 1
	}
	return start, end, true
}

func ifNoneMatchMatches(hdr, etag string) bool {
	for _, tok := range splitCommaTokens(hdr) {
		if tok == "*" || tok == etag {
			return true
		}
		if strings.HasPrefix(tok, "W/") && strings.TrimPrefix(tok, "W/") == etag {
			return true
		}
	}
	return false
}

func acceptsGzip(req *Request) bool {
	for _, v := range req.AllHeaders("Accept-Encoding") {
		for _, tok := range splitCommaTokens(v) {
			if semi := coreio.IndexByteString(tok, ';'); semi >= 0 {
				tok = coreio.TrimASCIISpace(tok[:semi])
			}
			if coreio.ToLowerASCII(tok) == "gzip" {
				return true
			}
		}
	}
	return false
}

// NewDefaultHandler creates the canonical #52 router serving /health, /echo, /stream, and sandboxed static files.
func NewDefaultHandler(rootDir string) (Handler, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(evalRoot)
	if err != nil || !st.IsDir() {
		return nil, errors.New("http1x: --root must be an existing directory")
	}

	return HandlerFunc(func(w *ResponseWriter, r *Request) {
		if r.Method == "GET" && r.Path == "/health" {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(200, []byte(`{"ok":true}`))
			return
		}
		if r.Method == "POST" && r.Path == "/echo" {
			if ct, ok := r.GetHeader("Content-Type"); ok {
				w.SetHeader("Content-Type", ct)
			} else {
				w.SetHeader("Content-Type", "application/octet-stream")
			}
			_ = w.WriteSimple(200, r.Body)
			return
		}
		if r.Method == "GET" && r.Path == "/stream" {
			w.SetHeader("Content-Type", "text/plain")
			if err := w.WriteStreamHead(200, -1); err != nil {
				return
			}
			_ = w.WriteStreamChunk([]byte("chunk1\n"))
			_ = w.WriteStreamChunk([]byte("chunk2\n"))
			_ = w.FinishStream()
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(405, []byte("Method Not Allowed\n"))
			return
		}

		rawRel := r.Path
		if strings.HasPrefix(rawRel, "/static/") {
			rawRel = strings.TrimPrefix(rawRel, "/static/")
		} else {
			rawRel = strings.TrimPrefix(rawRel, "/")
		}
		decoded, err := pathurl.PercentDecode(rawRel, false)
		if err != nil {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(400, []byte("Bad Path\n"))
			return
		}
		// Reject backslash, NUL, or any traversal before/after decoding
		if coreio.IndexByteString(decoded, '\\') >= 0 || coreio.IndexByteString(decoded, 0) >= 0 {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(403, []byte("Forbidden\n"))
			return
		}
		jailed, err := pathurl.JailResolve("/root", decoded)
		if err != nil {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(403, []byte("Forbidden\n"))
			return
		}
		relPosix := strings.TrimPrefix(jailed, "/root")
		relPosix = strings.TrimPrefix(relPosix, "/")
		if relPosix == "" {
			relPosix = "index.html"
		}
		fullPath := filepath.Join(evalRoot, filepath.FromSlash(relPosix))
		evalTarget, err := filepath.EvalSymlinks(fullPath)
		if err != nil {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(404, []byte("Not Found\n"))
			return
		}
		relCheck, err := filepath.Rel(evalRoot, evalTarget)
		if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(403, []byte("Forbidden\n"))
			return
		}
		fst, err := os.Stat(evalTarget)
		if err != nil || fst.IsDir() {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(404, []byte("Not Found\n"))
			return
		}
		data, err := os.ReadFile(evalTarget)
		if err != nil {
			w.SetHeader("Content-Type", "text/plain")
			_ = w.WriteSimple(500, []byte("Read Error\n"))
			return
		}

		sum := cryptox.SHA256Sum(data)
		etag := `"` + binx.HexEncodeLower(sum[:8]) + `"`
		w.SetHeader("ETag", etag)
		w.SetHeader("Accept-Ranges", "bytes")
		w.SetHeader("Content-Type", guessContentType(evalTarget))

		if inm, ok := r.GetHeader("If-None-Match"); ok && ifNoneMatchMatches(inm, etag) {
			_ = w.WriteSimple(304, nil)
			return
		}

		if rng, ok := r.GetHeader("Range"); ok {
			start, end, rok := parseByteRange(rng, int64(len(data)))
			if !rok {
				w.SetHeader("Content-Range", "bytes */"+coreio.FormatIntDecimal(int64(len(data))))
				_ = w.WriteSimple(416, nil)
				return
			}
			slice := data[start : end+1]
			w.SetHeader("Content-Range", "bytes "+coreio.FormatIntDecimal(start)+"-"+coreio.FormatIntDecimal(end)+"/"+coreio.FormatIntDecimal(int64(len(data))))
			_ = w.WriteSimple(206, slice)
			return
		}

		if acceptsGzip(r) {
			var gzBuf bytes.Buffer
			br := coreio.NewBufReader(bytes.NewReader(data))
			bw := coreio.NewBufWriter(&gzBuf)
			if err := deflatex.CompressGzip(br, bw, 1); err == nil {
				w.SetHeader("Content-Encoding", "gzip")
				w.SetHeader("Vary", "Accept-Encoding")
				_ = w.WriteSimple(200, gzBuf.Bytes())
				return
			}
		}
		_ = w.WriteSimple(200, data)
	}), nil
}

func guessContentType(path string) string {
	low := coreio.ToLowerASCII(path)
	switch {
	case strings.HasSuffix(low, ".json"):
		return "application/json"
	case strings.HasSuffix(low, ".html"), strings.HasSuffix(low, ".htm"):
		return "text/html; charset=utf-8"
	case strings.HasSuffix(low, ".txt"), strings.HasSuffix(low, ".log"):
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

// WaitGracefulShutdown waits for stdin EOF or SIGTERM/SIGINT, then calls shutdownFn.
func WaitGracefulShutdown(stdin io.Reader, shutdownFn func()) {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	eofCh := make(chan struct{})
	go func() {
		if stdin != nil {
			_, _ = io.Copy(io.Discard, stdin)
		}
		close(eofCh)
	}()

	select {
	case <-eofCh:
	case <-sigCh:
	}
	shutdownFn()
}

// CLI runs the http1-server command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	rootDir := ""
	readTimeoutMs := int64(DefaultReadTimeout / time.Millisecond)
	maxHeaderBytes := int64(DefaultMaxHeaderBytes)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "http1-server: --listen requires a value\n")
				return 2
			}
			i++
			listenAddr = args[i]
		case "--root":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "http1-server: --root requires a value\n")
				return 2
			}
			i++
			rootDir = args[i]
		case "--read-timeout-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "http1-server: --read-timeout-ms requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "http1-server: invalid --read-timeout-ms\n")
				return 2
			}
			readTimeoutMs = v
		case "--max-header-bytes":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "http1-server: --max-header-bytes requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "http1-server: invalid --max-header-bytes\n")
				return 2
			}
			maxHeaderBytes = v
		default:
			_, _ = io.WriteString(stderr, "http1-server: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || rootDir == "" {
		_, _ = io.WriteString(stderr, "usage: http1-server --listen <HOST:PORT> --root <STATIC_DIR> [--read-timeout-ms <T>] [--max-header-bytes <N>]\n")
		return 2
	}

	handler, err := NewDefaultHandler(rootDir)
	if err != nil {
		_, _ = io.WriteString(stderr, "http1-server: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "http1-server: listen failed: "+err.Error()+"\n")
		return 1
	}

	srv := NewServer(handler, ServerConfig{
		MaxHeaderBytes: int(maxHeaderBytes),
		MaxBodyBytes:   16 * 1024 * 1024,
		ReadTimeout:    time.Duration(readTimeoutMs) * time.Millisecond,
	})

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- srv.Serve(ln)
	}()

	WaitGracefulShutdown(stdin, func() {
		srv.Shutdown(1500 * time.Millisecond)
	})

	if serr := <-serveErrCh; serr != nil {
		_, _ = io.WriteString(stderr, "http1-server: "+serr.Error()+"\n")
		return 1
	}
	return 0
}


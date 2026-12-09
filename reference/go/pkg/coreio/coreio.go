package coreio

import (
	"errors"
	"io"
)

const DefaultBufSize = 32768

var ErrLimitExceeded = errors.New("coreio: input exceeds bounded size limit")

// BufReader provides chunked buffered byte and line reading directly over an io.Reader.
type BufReader struct {
	r   io.Reader
	buf []byte
	pos int
	end int
	eof bool
	err error
}

// NewBufReader creates a BufReader with the default 32 KiB buffer.
func NewBufReader(r io.Reader) *BufReader {
	return NewBufReaderSize(r, DefaultBufSize)
}

// NewBufReaderSize creates a BufReader with the given buffer size (clamped to >= 64).
func NewBufReaderSize(r io.Reader, size int) *BufReader {
	if size < 64 {
		size = 64
	}
	return &BufReader{
		r:   r,
		buf: make([]byte, size),
	}
}

func (br *BufReader) fill() error {
	if br.pos < br.end {
		return nil
	}
	br.pos = 0
	br.end = 0
	if br.err != nil {
		err := br.err
		br.err = nil
		return err
	}
	if br.eof {
		return io.EOF
	}
	for tries := 0; tries < 100; tries++ {
		n, err := br.r.Read(br.buf)
		if n > 0 {
			br.end = n
			if err == io.EOF {
				br.eof = true
			} else if err != nil {
				br.err = err
			}
			return nil
		}
		if err == io.EOF {
			br.eof = true
			return io.EOF
		}
		if err != nil {
			return err
		}
	}
	return io.ErrNoProgress
}

// ReadChunk reads raw bytes into dst, draining any buffered bytes first.
// Returns (0, io.EOF) when no more bytes remain.
func (br *BufReader) ReadChunk(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if br.pos < br.end {
		n := copy(dst, br.buf[br.pos:br.end])
		br.pos += n
		return n, nil
	}
	if br.err != nil {
		err := br.err
		br.err = nil
		return 0, err
	}
	if br.eof {
		return 0, io.EOF
	}
	for tries := 0; tries < 100; tries++ {
		n, err := br.r.Read(dst)
		if n > 0 {
			if err == io.EOF {
				br.eof = true
			} else if err != nil {
				br.err = err
			}
			return n, nil
		}
		if err == io.EOF {
			br.eof = true
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
	}
	return 0, io.ErrNoProgress
}

// Read implements io.Reader.
func (br *BufReader) Read(p []byte) (int, error) {
	return br.ReadChunk(p)
}

// ReadByte returns the next unread byte, or (0, io.EOF) at end of stream.
func (br *BufReader) ReadByte() (byte, error) {
	if br.pos < br.end {
		b := br.buf[br.pos]
		br.pos++
		return b, nil
	}
	if err := br.fill(); err != nil {
		return 0, err
	}
	b := br.buf[br.pos]
	br.pos++
	return b, nil
}

// PeekByte returns the next unread byte without consuming it.
func (br *BufReader) PeekByte() (byte, error) {
	if br.pos < br.end {
		return br.buf[br.pos], nil
	}
	if err := br.fill(); err != nil {
		return 0, err
	}
	return br.buf[br.pos], nil
}

// ConsumePrefix checks whether the stream begins with prefix; if so, it consumes prefix
// and returns (true, nil). Otherwise it leaves all bytes buffered and returns (false, nil).
func (br *BufReader) ConsumePrefix(prefix []byte) (bool, error) {
	need := len(prefix)
	if need == 0 {
		return true, nil
	}
	if need > len(br.buf) {
		return false, errors.New("coreio: prefix exceeds buffer size")
	}
	for br.end-br.pos < need {
		if br.eof || br.err != nil {
			break
		}
		if br.pos > 0 {
			n := copy(br.buf, br.buf[br.pos:br.end])
			br.pos = 0
			br.end = n
		}
		n, err := br.r.Read(br.buf[br.end:])
		if n > 0 {
			br.end += n
		}
		if err == io.EOF {
			br.eof = true
			break
		}
		if err != nil {
			br.err = err
			break
		}
		if n == 0 {
			break
		}
	}
	if br.end-br.pos < need {
		if br.end-br.pos == 0 && br.err != nil {
			err := br.err
			br.err = nil
			return false, err
		}
		return false, nil
	}
	for i := 0; i < need; i++ {
		if br.buf[br.pos+i] != prefix[i] {
			return false, nil
		}
	}
	br.pos += need
	return true, nil
}

// ReadLineInto reads the next line (up to and including '\n', or EOF) into dst[:0].
// Returns (dst, nil) if at least one byte was read, or (nil, io.EOF) when 0 bytes remain.
func (br *BufReader) ReadLineInto(dst []byte) ([]byte, error) {
	dst = dst[:0]
	for {
		if br.pos < br.end {
			avail := br.buf[br.pos:br.end]
			idx := IndexByte(avail, '\n')
			if idx >= 0 {
				dst = append(dst, avail[:idx+1]...)
				br.pos += idx + 1
				return dst, nil
			}
			dst = append(dst, avail...)
			br.pos = br.end
		}
		err := br.fill()
		if err == io.EOF {
			if len(dst) > 0 {
				return dst, nil
			}
			return nil, io.EOF
		}
		if err != nil {
			return dst, err
		}
	}
}

// ReadLine allocates and returns the next line (including trailing '\n' if present).
func (br *BufReader) ReadLine() ([]byte, error) {
	line, err := br.ReadLineInto(nil)
	if err != nil {
		return nil, err
	}
	return line, nil
}

// ReadAllBounded reads all remaining bytes up to maxBytes, returning ErrLimitExceeded if larger.
func (br *BufReader) ReadAllBounded(maxBytes int64) ([]byte, error) {
	var out []byte
	var chunk [DefaultBufSize]byte
	for {
		n, err := br.ReadChunk(chunk[:])
		if n > 0 {
			if int64(len(out))+int64(n) > maxBytes {
				return nil, ErrLimitExceeded
			}
			out = append(out, chunk[:n]...)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// BufWriter provides chunked buffered byte writing directly over an io.Writer.
type BufWriter struct {
	w   io.Writer
	buf []byte
	n   int
}

// NewBufWriter creates a BufWriter with the default 32 KiB buffer.
func NewBufWriter(w io.Writer) *BufWriter {
	return NewBufWriterSize(w, DefaultBufSize)
}

// NewBufWriterSize creates a BufWriter with the given buffer size (clamped to >= 64).
func NewBufWriterSize(w io.Writer, size int) *BufWriter {
	if size < 64 {
		size = 64
	}
	return &BufWriter{
		w:   w,
		buf: make([]byte, size),
	}
}

func (bw *BufWriter) writeFull(p []byte) error {
	for len(p) > 0 {
		n, err := bw.w.Write(p)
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

// Flush writes all buffered bytes to the underlying writer.
func (bw *BufWriter) Flush() error {
	if bw.n == 0 {
		return nil
	}
	err := bw.writeFull(bw.buf[:bw.n])
	bw.n = 0
	return err
}

// WriteBytes buffers or writes p completely.
func (bw *BufWriter) WriteBytes(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if bw.n+len(p) <= len(bw.buf) {
		copy(bw.buf[bw.n:], p)
		bw.n += len(p)
		return nil
	}
	if bw.n > 0 {
		if err := bw.Flush(); err != nil {
			return err
		}
	}
	if len(p) >= len(bw.buf) {
		return bw.writeFull(p)
	}
	copy(bw.buf[bw.n:], p)
	bw.n += len(p)
	return nil
}

// Write implements io.Writer.
func (bw *BufWriter) Write(p []byte) (int, error) {
	if err := bw.WriteBytes(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// WriteByte writes a single byte.
func (bw *BufWriter) WriteByte(b byte) error {
	if bw.n == len(bw.buf) {
		if err := bw.Flush(); err != nil {
			return err
		}
	}
	bw.buf[bw.n] = b
	bw.n++
	return nil
}

// WriteString writes s without allocating a temporary []byte.
func (bw *BufWriter) WriteString(s string) error {
	for len(s) > 0 {
		if bw.n == len(bw.buf) {
			if err := bw.Flush(); err != nil {
				return err
			}
		}
		copied := copy(bw.buf[bw.n:], s)
		bw.n += copied
		s = s[copied:]
	}
	return nil
}

// AppendUintDecimal appends the ASCII base-10 representation of v to dst.
func AppendUintDecimal(dst []byte, v uint64) []byte {
	var tmp [20]byte
	i := len(tmp)
	for {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			break
		}
	}
	return append(dst, tmp[i:]...)
}

// FormatUintDecimal formats v as an ASCII base-10 string.
func FormatUintDecimal(v uint64) string {
	var tmp [20]byte
	i := len(tmp)
	for {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			break
		}
	}
	return string(tmp[i:])
}

// AppendIntDecimal appends the ASCII base-10 representation of v to dst.
func AppendIntDecimal(dst []byte, v int64) []byte {
	if v < 0 {
		dst = append(dst, '-')
		// Safely convert MinInt64 without signed overflow.
		u := uint64(-(v+1)) + 1
		return AppendUintDecimal(dst, u)
	}
	return AppendUintDecimal(dst, uint64(v))
}

// FormatIntDecimal formats v as an ASCII base-10 string.
func FormatIntDecimal(v int64) string {
	var tmp [24]byte
	return string(AppendIntDecimal(tmp[:0], v))
}

// ParseUint64 parses a strict non-empty ASCII unsigned base-10 integer (no sign, no spaces).
func ParseUint64(s string) (uint64, bool) {
	if len(s) == 0 {
		return 0, false
	}
	const maxUint64 = ^uint64(0)
	const cutoff = maxUint64 / 10
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > cutoff {
			return 0, false
		}
		v10 := v * 10
		if v10 > maxUint64-d {
			return 0, false
		}
		v = v10 + d
	}
	return v, true
}

// ParseInt64 parses a strict ASCII signed base-10 integer (optional leading '+' or '-').
func ParseInt64(s string) (int64, bool) {
	if len(s) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if s[0] == '-' {
		neg = true
		i = 1
	} else if s[0] == '+' {
		i = 1
	}
	if i >= len(s) {
		return 0, false
	}
	const maxInt64 = uint64(1<<63 - 1)
	const minInt64Abs = uint64(1 << 63)
	limit := maxInt64
	if neg {
		limit = minInt64Abs
	}
	cutoff := limit / 10
	var u uint64
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if u > cutoff {
			return 0, false
		}
		u10 := u * 10
		if u10 > limit-d {
			return 0, false
		}
		u = u10 + d
	}
	if neg {
		if u == minInt64Abs {
			return -1 << 63, true
		}
		return -int64(u), true
	}
	return int64(u), true
}

// IndexByte returns the index of the first occurrence of target in b, or -1 if absent.
func IndexByte(b []byte, target byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] == target {
			return i
		}
	}
	return -1
}

// IndexByteString returns the index of the first occurrence of target in s, or -1 if absent.
func IndexByteString(s string, target byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == target {
			return i
		}
	}
	return -1
}

// EqualBytes reports whether a and b have identical lengths and bytes.
func EqualBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// CompareBytes compares a and b lexicographically by unsigned byte value.
func CompareBytes(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// CompareStrings compares a and b lexicographically by unsigned byte value.
func CompareStrings(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// StripEOL removes a single trailing "\r\n" or "\n" from b.
func StripEOL(b []byte) []byte {
	n := len(b)
	if n > 0 && b[n-1] == '\n' {
		n--
		if n > 0 && b[n-1] == '\r' {
			n--
		}
	}
	return b[:n]
}

// StripEOLString removes a single trailing "\r\n" or "\n" from s.
func StripEOLString(s string) string {
	n := len(s)
	if n > 0 && s[n-1] == '\n' {
		n--
		if n > 0 && s[n-1] == '\r' {
			n--
		}
	}
	return s[:n]
}

// TrimASCIISpace removes leading and trailing ASCII spaces (' ') and tabs ('\t').
func TrimASCIISpace(s string) string {
	lo := 0
	for lo < len(s) && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	hi := len(s)
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[lo:hi]
}

// TrimASCIIWhitespace removes leading and trailing ASCII ' ', '\t', '\r', '\n'.
func TrimASCIIWhitespace(s string) string {
	lo := 0
	for lo < len(s) && (s[lo] == ' ' || s[lo] == '\t' || s[lo] == '\r' || s[lo] == '\n') {
		lo++
	}
	hi := len(s)
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t' || s[hi-1] == '\r' || s[hi-1] == '\n') {
		hi--
	}
	return s[lo:hi]
}

// ToLowerASCII folds ASCII 'A'..'Z' to 'a'..'z', leaving all other bytes unchanged.
func ToLowerASCII(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

// ToLowerASCIIInPlace folds ASCII 'A'..'Z' to 'a'..'z' inside b.
func ToLowerASCIIInPlace(b []byte) {
	for i := 0; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
}

package tarx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

const BlockSize = 512

const (
	TypeReg      byte = '0'
	TypeRegA     byte = 0
	TypeLink     byte = '1'
	TypeSymlink  byte = '2'
	TypeDir      byte = '5'
)

func init() {
	// Keep explicit DAG references to #06 sortx, #11 jsonx, #12 clispec, #21 binx.
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower
	_ = jsonx.KindNull
	var dummy []int
	sortx.SortStable(dummy, func(a, b int) int { return a - b })
}

// Header describes one POSIX.1-1988 USTAR archive entry.
type Header struct {
	Path     string
	Mode     uint64
	UID      uint64
	GID      uint64
	Size     uint64
	MTime    uint64
	Typeflag byte
	Linkname string
	Uname    string
	Gname    string
}

// TypeString returns the normalized JSON type label for h.Typeflag.
func (h *Header) TypeString() string {
	switch h.Typeflag {
	case TypeReg, TypeRegA:
		return "file"
	case TypeDir:
		return "dir"
	case TypeSymlink:
		return "symlink"
	case TypeLink:
		return "hardlink"
	default:
		return "other"
	}
}

// ModeOctal4 formats the permission bits (mode & 0o7777) as a 4-digit octal string.
func ModeOctal4(mode uint64) string {
	m := mode & 0o7777
	var b [4]byte
	b[0] = byte('0' + ((m >> 9) & 7))
	b[1] = byte('0' + ((m >> 6) & 7))
	b[2] = byte('0' + ((m >> 3) & 7))
	b[3] = byte('0' + (m & 7))
	return string(b[:])
}

// ComputeChecksum computes the unsigned byte sum over a 512-byte tar header
// treating bytes [148..155] as ASCII spaces (0x20).
func ComputeChecksum(hdr *[BlockSize]byte) uint32 {
	var sum uint32
	for i := 0; i < BlockSize; i++ {
		if i >= 148 && i <= 155 {
			sum += 0x20
		} else {
			sum += uint32(hdr[i])
		}
	}
	return sum
}

func isZeroBlock(b *[BlockSize]byte) bool {
	for i := 0; i < BlockSize; i++ {
		if b[i] != 0 {
			return false
		}
	}
	return true
}

func parseOctalField(field []byte, allowEmpty bool) (uint64, error) {
	start := 0
	for start < len(field) && (field[start] == ' ' || field[start] == 0) {
		start++
	}
	end := len(field)
	for end > start && (field[end-1] == ' ' || field[end-1] == 0) {
		end--
	}
	// Also stop at first NUL inside remaining bytes (tar C-string padding).
	for i := start; i < end; i++ {
		if field[i] == 0 {
			end = i
			break
		}
	}
	for end > start && field[end-1] == ' ' {
		end--
	}
	if start == end {
		if allowEmpty {
			return 0, nil
		}
		return 0, errors.New("tarx: empty required octal field")
	}
	var val uint64
	for i := start; i < end; i++ {
		b := field[i]
		if b < '0' || b > '7' {
			return 0, errors.New("tarx: invalid octal digit in header")
		}
		if val > (uint64(1)<<61)-1 {
			return 0, errors.New("tarx: octal field overflow")
		}
		val = (val << 3) | uint64(b-'0')
	}
	return val, nil
}

func writeOctalField(dst []byte, val uint64) error {
	digits := len(dst) - 1
	for i := digits - 1; i >= 0; i-- {
		dst[i] = byte('0' + (val & 7))
		val >>= 3
	}
	if val != 0 {
		return errors.New("tarx: integer value exceeds USTAR octal field width")
	}
	dst[digits] = 0
	return nil
}

func extractCString(b []byte) string {
	end := len(b)
	for i := 0; i < len(b); i++ {
		if b[i] == 0 {
			end = i
			break
		}
	}
	return string(b[:end])
}

// SplitUSTARPath splits path into USTAR prefix (<= 155) and name (<= 100).
func SplitUSTARPath(path string) (prefix, name string, err error) {
	if len(path) == 0 {
		return "", "", errors.New("tarx: empty path")
	}
	if len(path) <= 100 {
		return "", path, nil
	}
	if len(path) > 255 {
		return "", "", errors.New("tarx: path exceeds USTAR 255-byte limit")
	}
	best := -1
	maxIdx := 155
	if len(path)-2 < maxIdx {
		maxIdx = len(path) - 2
	}
	for i := 1; i <= maxIdx; i++ {
		if path[i] == '/' && len(path)-i-1 <= 100 {
			best = i
		}
	}
	if best < 0 {
		return "", "", errors.New("tarx: path cannot be split into USTAR prefix(<=155)/name(<=100)")
	}
	return path[:best], path[best+1:], nil
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasWindowsDrive(p string) bool {
	return len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':'
}

func hasDotDotSegment(p string) bool {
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
		if p[start:i] == ".." {
			return true
		}
	}
	return false
}

func parentDirPosix(p string) string {
	trimmed := p
	for len(trimmed) > 0 && trimmed[len(trimmed)-1] == '/' {
		trimmed = trimmed[:len(trimmed)-1]
	}
	lastSlash := -1
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] == '/' {
			lastSlash = i
			break
		}
	}
	if lastSlash < 0 {
		return ""
	}
	return trimmed[:lastSlash]
}

// VerifySafePath enforces strict Zip-Slip and symlink/hardlink escape safety using #07 pathurl.JailResolve.
// Returns the clean relative POSIX path inside the archive root (without leading '/').
func VerifySafePath(entryPath string, typeflag byte, linkname string) (string, error) {
	if len(entryPath) == 0 {
		return "", errors.New("tarx: empty entry path")
	}
	if coreio.IndexByteString(entryPath, 0) >= 0 {
		return "", errors.New("tarx: entry path contains NUL byte")
	}
	if coreio.IndexByteString(entryPath, '\\') >= 0 {
		return "", errors.New("tarx: entry path contains backslash")
	}
	if entryPath[0] == '/' || hasWindowsDrive(entryPath) {
		return "", errors.New("tarx: absolute or drive-prefixed entry path rejected: " + entryPath)
	}
	if hasDotDotSegment(entryPath) {
		return "", errors.New("tarx: '..' traversal segment rejected: " + entryPath)
	}
	resolved, err := pathurl.JailResolve("/jail", entryPath)
	if err != nil {
		return "", errors.New("tarx: path escapes jail: " + err.Error())
	}
	if resolved == "/jail" {
		if typeflag != TypeDir {
			return "", errors.New("tarx: non-directory entry resolves to root")
		}
	}

	if typeflag == TypeSymlink || typeflag == TypeLink {
		if len(linkname) == 0 {
			return "", errors.New("tarx: empty link target")
		}
		if coreio.IndexByteString(linkname, 0) >= 0 || coreio.IndexByteString(linkname, '\\') >= 0 {
			return "", errors.New("tarx: unsafe characters in link target: " + linkname)
		}
		if linkname[0] == '/' || hasWindowsDrive(linkname) {
			return "", errors.New("tarx: absolute or drive-prefixed link target rejected: " + linkname)
		}
		targetRel := linkname
		if typeflag == TypeSymlink {
			dir := parentDirPosix(entryPath)
			if len(dir) > 0 {
				targetRel = dir + "/" + linkname
			}
		}
		if _, jerr := pathurl.JailResolve("/jail", targetRel); jerr != nil {
			return "", errors.New("tarx: link target escapes archive root: " + linkname)
		}
	}

	if resolved == "/jail" {
		return ".", nil
	}
	return resolved[len("/jail/"):], nil
}

// NormalizeCreatePath converts a CLI file path (including Windows backslashes) into a clean
// relative POSIX archive path, rejecting absolute paths, drive letters, and '..' traversal.
func NormalizeCreatePath(raw string) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("tarx: empty input path")
	}
	if coreio.IndexByteString(raw, 0) >= 0 {
		return "", errors.New("tarx: path contains NUL byte")
	}
	if hasWindowsDrive(raw) || raw[0] == '/' || raw[0] == '\\' {
		return "", errors.New("tarx: absolute or drive-prefixed path forbidden in create: " + raw)
	}
	buf := make([]byte, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' {
			buf[i] = '/'
		} else {
			buf[i] = raw[i]
		}
	}
	posix := string(buf)
	if hasDotDotSegment(posix) {
		return "", errors.New("tarx: '..' traversal forbidden in create: " + raw)
	}
	resolved, err := pathurl.JailResolve("/jail", posix)
	if err != nil || resolved == "/jail" {
		return "", errors.New("tarx: invalid relative path for create: " + raw)
	}
	return resolved[len("/jail/"):], nil
}

// PaddedRemainder returns the number of zero padding bytes needed to align size to 512 bytes.
func PaddedRemainder(size uint64) uint64 {
	rem := size % BlockSize
	if rem == 0 {
		return 0
	}
	return BlockSize - rem
}

// Writer streams POSIX.1-1988 USTAR entries into a coreio.BufWriter.
type Writer struct {
	bw          *coreio.BufWriter
	curExpected uint64
	curWritten  uint64
	inPayload   bool
	closed      bool
	zeroBlock   [BlockSize]byte
}

// NewWriter creates a streaming USTAR Writer over bw.
func NewWriter(bw *coreio.BufWriter) *Writer {
	return &Writer{bw: bw}
}

// WriteHeader encodes and writes a 512-byte POSIX.1-1988 USTAR header.
func (w *Writer) WriteHeader(h *Header) error {
	if w.closed {
		return errors.New("tarx: write after close")
	}
	if w.inPayload {
		if err := w.finishPayload(); err != nil {
			return err
		}
	}
	prefix, name, err := SplitUSTARPath(h.Path)
	if err != nil {
		return err
	}
	if len(h.Linkname) > 100 {
		return errors.New("tarx: linkname exceeds 100-byte USTAR limit")
	}

	var hdr [BlockSize]byte
	copy(hdr[0:100], name)
	mode := h.Mode
	if mode == 0 {
		if h.Typeflag == TypeDir {
			mode = 0o755
		} else {
			mode = 0o644
		}
	}
	if err := writeOctalField(hdr[100:108], mode); err != nil {
		return err
	}
	if err := writeOctalField(hdr[108:116], h.UID); err != nil {
		return err
	}
	if err := writeOctalField(hdr[116:124], h.GID); err != nil {
		return err
	}
	size := h.Size
	if h.Typeflag == TypeDir || h.Typeflag == TypeSymlink || h.Typeflag == TypeLink {
		size = 0
	}
	if err := writeOctalField(hdr[124:136], size); err != nil {
		return err
	}
	if err := writeOctalField(hdr[136:148], h.MTime); err != nil {
		return err
	}
	tf := h.Typeflag
	if tf == 0 {
		tf = TypeReg
	}
	hdr[156] = tf
	copy(hdr[157:257], h.Linkname)
	copy(hdr[257:263], "ustar\x00")
	copy(hdr[263:265], "00")
	copy(hdr[265:297], h.Uname)
	copy(hdr[297:329], h.Gname)
	_ = writeOctalField(hdr[329:337], 0)
	_ = writeOctalField(hdr[337:345], 0)
	copy(hdr[345:500], prefix)

	sum := ComputeChecksum(&hdr)
	// Write 6 octal digits + '\0' + ' ' into [148..155].
	if err := writeOctalField(hdr[148:155], uint64(sum)); err != nil {
		return err
	}
	hdr[155] = ' '

	if err := w.bw.WriteBytes(hdr[:]); err != nil {
		return err
	}
	w.curExpected = size
	w.curWritten = 0
	w.inPayload = size > 0
	return nil
}

// WritePayload streams raw file payload bytes for the current entry.
func (w *Writer) WritePayload(r *coreio.BufReader) error {
	if !w.inPayload {
		return nil
	}
	buf := make([]byte, 32*1024)
	for w.curWritten < w.curExpected {
		rem := w.curExpected - w.curWritten
		toRead := len(buf)
		if rem < uint64(toRead) {
			toRead = int(rem)
		}
		n, err := r.ReadChunk(buf[:toRead])
		if n > 0 {
			if werr := w.bw.WriteBytes(buf[:n]); werr != nil {
				return werr
			}
			w.curWritten += uint64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return w.finishPayload()
}

// WritePayloadBytes writes an in-memory payload slice for the current entry.
func (w *Writer) WritePayloadBytes(p []byte) error {
	if !w.inPayload && len(p) == 0 {
		return nil
	}
	if uint64(len(p)) != w.curExpected {
		return errors.New("tarx: payload byte count does not match header size")
	}
	if err := w.bw.WriteBytes(p); err != nil {
		return err
	}
	w.curWritten = uint64(len(p))
	return w.finishPayload()
}

func (w *Writer) finishPayload() error {
	if w.curWritten != w.curExpected {
		return errors.New("tarx: short payload write compared to header size")
	}
	pad := PaddedRemainder(w.curExpected)
	if pad > 0 {
		if err := w.bw.WriteBytes(w.zeroBlock[:pad]); err != nil {
			return err
		}
	}
	w.inPayload = false
	w.curExpected = 0
	w.curWritten = 0
	return nil
}

// Close pads any pending payload, writes the standard 1024-byte (2 zero blocks) EOF marker, and flushes.
func (w *Writer) Close() error {
	if w.closed {
		return nil
	}
	if w.inPayload {
		if err := w.finishPayload(); err != nil {
			return err
		}
	}
	if err := w.bw.WriteBytes(w.zeroBlock[:]); err != nil {
		return err
	}
	if err := w.bw.WriteBytes(w.zeroBlock[:]); err != nil {
		return err
	}
	w.closed = true
	return w.bw.Flush()
}

// Reader streams POSIX.1-1988 USTAR entries from a coreio.BufReader in O(1) memory.
type Reader struct {
	br          *coreio.BufReader
	remPayload  uint64
	remPadding  uint64
	scratch     [32 * 1024]byte
	eof         bool
}

// NewReader creates a streaming USTAR Reader over br.
func NewReader(br *coreio.BufReader) *Reader {
	return &Reader{br: br}
}

func (r *Reader) readExact(dst []byte) (int, error) {
	got := 0
	for got < len(dst) {
		n, err := r.br.ReadChunk(dst[got:])
		got += n
		if err == io.EOF {
			return got, io.EOF
		}
		if err != nil {
			return got, err
		}
	}
	return got, nil
}

func (r *Reader) discardExact(n uint64) error {
	for n > 0 {
		step := uint64(len(r.scratch))
		if n < step {
			step = n
		}
		got, err := r.readExact(r.scratch[:step])
		n -= uint64(got)
		if err != nil {
			if err == io.EOF {
				return errors.New("tarx: truncated archive payload/padding")
			}
			return err
		}
	}
	return nil
}

// NextHeader skips any unread bytes of the previous entry and reads/verifies the next 512B header.
// Returns (nil, io.EOF) cleanly on two zero blocks or clean EOF at a block boundary.
func (r *Reader) NextHeader() (*Header, error) {
	if r.eof {
		return nil, io.EOF
	}
	if r.remPayload+r.remPadding > 0 {
		if err := r.discardExact(r.remPayload + r.remPadding); err != nil {
			return nil, err
		}
		r.remPayload = 0
		r.remPadding = 0
	}

	var blk [BlockSize]byte
	got, err := r.readExact(blk[:])
	if err == io.EOF {
		if got == 0 {
			r.eof = true
			return nil, io.EOF
		}
		return nil, errors.New("tarx: truncated 512-byte header block")
	}
	if err != nil {
		return nil, err
	}

	if isZeroBlock(&blk) {
		// Expect a second zero block (or clean EOF).
		var blk2 [BlockSize]byte
		got2, err2 := r.readExact(blk2[:])
		if err2 == io.EOF {
			if got2 == 0 {
				r.eof = true
				return nil, io.EOF
			}
			return nil, errors.New("tarx: truncated EOF trailer block")
		}
		if err2 != nil {
			return nil, err2
		}
		if !isZeroBlock(&blk2) {
			return nil, errors.New("tarx: unexpected non-zero block after zero trailer block")
		}
		r.eof = true
		return nil, io.EOF
	}

	wantSum, err := parseOctalField(blk[148:156], false)
	if err != nil {
		return nil, errors.New("tarx: invalid header checksum field")
	}
	gotSum := uint64(ComputeChecksum(&blk))
	if wantSum != gotSum {
		return nil, errors.New("tarx: header checksum mismatch")
	}

	mode, err := parseOctalField(blk[100:108], true)
	if err != nil {
		return nil, err
	}
	uid, err := parseOctalField(blk[108:116], true)
	if err != nil {
		return nil, err
	}
	gid, err := parseOctalField(blk[116:124], true)
	if err != nil {
		return nil, err
	}
	size, err := parseOctalField(blk[124:136], false)
	if err != nil {
		return nil, err
	}
	mtime, err := parseOctalField(blk[136:148], true)
	if err != nil {
		return nil, err
	}
	// Validate optional devmajor/devminor if populated.
	if _, err := parseOctalField(blk[329:337], true); err != nil {
		return nil, err
	}
	if _, err := parseOctalField(blk[337:345], true); err != nil {
		return nil, err
	}

	name := extractCString(blk[0:100])
	magic := string(blk[257:263])
	fullPath := name
	if magic == "ustar\x00" {
		prefix := extractCString(blk[345:500])
		if len(prefix) > 0 {
			fullPath = prefix + "/" + name
		}
	}

	tf := blk[156]
	if tf == 0 {
		tf = TypeReg
	}
	if tf == TypeDir || tf == TypeSymlink || tf == TypeLink {
		if size != 0 {
			return nil, errors.New("tarx: non-file entry cannot have non-zero payload size")
		}
	}

	r.remPayload = size
	r.remPadding = PaddedRemainder(size)

	return &Header{
		Path:     fullPath,
		Mode:     mode,
		UID:      uid,
		GID:      gid,
		Size:     size,
		MTime:    mtime,
		Typeflag: tf,
		Linkname: extractCString(blk[157:257]),
		Uname:    extractCString(blk[265:297]),
		Gname:    extractCString(blk[297:329]),
	}, nil
}

// ReadPayload streams the current entry's exact payload bytes into bw and consumes its 512B padding.
func (r *Reader) ReadPayload(bw *coreio.BufWriter) error {
	for r.remPayload > 0 {
		step := uint64(len(r.scratch))
		if r.remPayload < step {
			step = r.remPayload
		}
		got, err := r.readExact(r.scratch[:step])
		if got > 0 {
			if werr := bw.WriteBytes(r.scratch[:got]); werr != nil {
				return werr
			}
			r.remPayload -= uint64(got)
		}
		if err != nil {
			if err == io.EOF {
				return errors.New("tarx: truncated entry payload")
			}
			return err
		}
	}
	if r.remPadding > 0 {
		if err := r.discardExact(r.remPadding); err != nil {
			return err
		}
		r.remPadding = 0
	}
	return bw.Flush()
}

// SkipPayload verifies the current entry's full payload and padding exist without storing them.
func (r *Reader) SkipPayload() error {
	total := r.remPayload + r.remPadding
	r.remPayload = 0
	r.remPadding = 0
	if total == 0 {
		return nil
	}
	return r.discardExact(total)
}

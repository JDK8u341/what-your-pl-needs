package utf8x

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

const (
	ReplacementRune uint32 = 0xFFFD
	MaxRune         uint32 = 0x10FFFF
)

var replacementBytes = [3]byte{0xEF, 0xBF, 0xBD}

// ValidScalar reports whether r is a valid Unicode scalar value
// (U+0000..U+D7FF or U+E000..U+10FFFF).
func ValidScalar(r uint32) bool {
	return r <= MaxRune && (r < 0xD800 || r > 0xDFFF)
}

// DecodeNext decodes the next UTF-8 sequence from b strictly according to
// RFC 3629 / Unicode Standard Table 3-7 with maximal-subpart resynchronization.
// On empty input it returns (0, 0, false).
// On ill-formed input it returns (0xFFFD, maximalSubpartLen, false).
func DecodeNext(b []byte) (r uint32, width int, valid bool) {
	n := len(b)
	if n == 0 {
		return 0, 0, false
	}
	b0 := b[0]
	if b0 <= 0x7F {
		return uint32(b0), 1, true
	}
	if b0 >= 0xC2 && b0 <= 0xDF {
		if n < 2 || b[1] < 0x80 || b[1] > 0xBF {
			return ReplacementRune, 1, false
		}
		return (uint32(b0&0x1F) << 6) | uint32(b[1]&0x3F), 2, true
	}
	if b0 >= 0xE0 && b0 <= 0xEF {
		var min2, max2 byte = 0x80, 0xBF
		if b0 == 0xE0 {
			min2 = 0xA0
		} else if b0 == 0xED {
			max2 = 0x9F
		}
		if n < 2 || b[1] < min2 || b[1] > max2 {
			return ReplacementRune, 1, false
		}
		if n < 3 || b[2] < 0x80 || b[2] > 0xBF {
			return ReplacementRune, 2, false
		}
		cp := (uint32(b0&0x0F) << 12) | (uint32(b[1]&0x3F) << 6) | uint32(b[2]&0x3F)
		return cp, 3, true
	}
	if b0 >= 0xF0 && b0 <= 0xF4 {
		var min2, max2 byte = 0x80, 0xBF
		if b0 == 0xF0 {
			min2 = 0x90
		} else if b0 == 0xF4 {
			max2 = 0x8F
		}
		if n < 2 || b[1] < min2 || b[1] > max2 {
			return ReplacementRune, 1, false
		}
		if n < 3 || b[2] < 0x80 || b[2] > 0xBF {
			return ReplacementRune, 2, false
		}
		if n < 4 || b[3] < 0x80 || b[3] > 0xBF {
			return ReplacementRune, 3, false
		}
		cp := (uint32(b0&0x07) << 18) | (uint32(b[1]&0x3F) << 12) | (uint32(b[2]&0x3F) << 6) | uint32(b[3]&0x3F)
		return cp, 4, true
	}
	return ReplacementRune, 1, false
}

// EncodeRune encodes Unicode scalar value r into dst and returns the number of bytes written.
// Invalid scalars (surrogates or > U+10FFFF) are encoded as U+FFFD.
// Returns 0 if dst does not have sufficient capacity.
func EncodeRune(r uint32, dst []byte) int {
	if !ValidScalar(r) {
		r = ReplacementRune
	}
	switch {
	case r <= 0x7F:
		if len(dst) < 1 {
			return 0
		}
		dst[0] = byte(r)
		return 1
	case r <= 0x7FF:
		if len(dst) < 2 {
			return 0
		}
		dst[0] = byte(0xC0 | (r >> 6))
		dst[1] = byte(0x80 | (r & 0x3F))
		return 2
	case r <= 0xFFFF:
		if len(dst) < 3 {
			return 0
		}
		dst[0] = byte(0xE0 | (r >> 12))
		dst[1] = byte(0x80 | ((r >> 6) & 0x3F))
		dst[2] = byte(0x80 | (r & 0x3F))
		return 3
	default:
		if len(dst) < 4 {
			return 0
		}
		dst[0] = byte(0xF0 | (r >> 18))
		dst[1] = byte(0x80 | ((r >> 12) & 0x3F))
		dst[2] = byte(0x80 | ((r >> 6) & 0x3F))
		dst[3] = byte(0x80 | (r & 0x3F))
		return 4
	}
}

// Validate reports whether b consists entirely of well-formed RFC 3629 UTF-8 sequences.
func Validate(b []byte) bool {
	for i := 0; i < len(b); {
		if b[i] <= 0x7F {
			i++
			continue
		}
		_, w, ok := DecodeNext(b[i:])
		if !ok {
			return false
		}
		i += w
	}
	return true
}

// RuneCount returns the total number of Unicode scalars (including U+FFFD maximal-subpart replacements).
func RuneCount(b []byte) int {
	count := 0
	for i := 0; i < len(b); {
		if b[i] <= 0x7F {
			i++
			count++
			continue
		}
		_, w, _ := DecodeNext(b[i:])
		i += w
		count++
	}
	return count
}

// Stats holds streaming UTF-8 validation and sanitization counters.
type Stats struct {
	Bytes   uint64
	Chars   uint64
	Lines   uint64
	Invalid uint64
}

// StreamSanitizer is a chunk-boundary-safe RFC 3629 / Table 3-7 streaming validator & sanitizer.
type StreamSanitizer struct {
	pendingBuf [4]byte
	pendingLen int
	needTotal  int
	minNext    byte
	maxNext    byte
	stats      Stats
}

// NewStreamSanitizer creates a ready-to-use StreamSanitizer.
func NewStreamSanitizer() *StreamSanitizer {
	return &StreamSanitizer{}
}

// Stats returns the current counters.
func (s *StreamSanitizer) Stats() Stats {
	return s.stats
}

func (s *StreamSanitizer) startSeq(b byte, need int, min2, max2 byte) {
	s.pendingBuf[0] = b
	s.pendingLen = 1
	s.needTotal = need
	s.minNext = min2
	s.maxNext = max2
}

func (s *StreamSanitizer) emitFFFD(out *coreio.BufWriter) error {
	s.stats.Chars++
	s.stats.Invalid++
	if out == nil {
		return nil
	}
	return out.WriteBytes(replacementBytes[:])
}

// FeedByte processes a single raw input byte.
func (s *StreamSanitizer) FeedByte(b byte, out *coreio.BufWriter) error {
	s.stats.Bytes++
	if b == '\n' {
		s.stats.Lines++
	}

	if s.needTotal > 0 {
		if b >= s.minNext && b <= s.maxNext {
			s.pendingBuf[s.pendingLen] = b
			s.pendingLen++
			s.minNext = 0x80
			s.maxNext = 0xBF
			if s.pendingLen == s.needTotal {
				n := s.needTotal
				s.pendingLen = 0
				s.needTotal = 0
				s.stats.Chars++
				if out != nil {
					return out.WriteBytes(s.pendingBuf[:n])
				}
			}
			return nil
		}
		// Pending prefix is one maximal subpart.
		s.pendingLen = 0
		s.needTotal = 0
		if err := s.emitFFFD(out); err != nil {
			return err
		}
		// Fall through to process byte b from ground state.
	}

	switch {
	case b <= 0x7F:
		s.stats.Chars++
		if out != nil {
			return out.WriteByte(b)
		}
		return nil
	case b >= 0xC2 && b <= 0xDF:
		s.startSeq(b, 2, 0x80, 0xBF)
		return nil
	case b == 0xE0:
		s.startSeq(b, 3, 0xA0, 0xBF)
		return nil
	case (b >= 0xE1 && b <= 0xEC) || (b >= 0xEE && b <= 0xEF):
		s.startSeq(b, 3, 0x80, 0xBF)
		return nil
	case b == 0xED:
		s.startSeq(b, 3, 0x80, 0x9F)
		return nil
	case b == 0xF0:
		s.startSeq(b, 4, 0x90, 0xBF)
		return nil
	case b >= 0xF1 && b <= 0xF3:
		s.startSeq(b, 4, 0x80, 0xBF)
		return nil
	case b == 0xF4:
		s.startSeq(b, 4, 0x80, 0x8F)
		return nil
	default:
		return s.emitFFFD(out)
	}
}

// FeedChunk processes an arbitrary byte chunk, accelerating contiguous ASCII runs.
func (s *StreamSanitizer) FeedChunk(chunk []byte, out *coreio.BufWriter) error {
	i := 0
	n := len(chunk)
	for i < n {
		if s.needTotal == 0 && chunk[i] <= 0x7F {
			start := i
			lines := uint64(0)
			for i < n && chunk[i] <= 0x7F {
				if chunk[i] == '\n' {
					lines++
				}
				i++
			}
			runLen := uint64(i - start)
			s.stats.Bytes += runLen
			s.stats.Chars += runLen
			s.stats.Lines += lines
			if out != nil {
				if err := out.WriteBytes(chunk[start:i]); err != nil {
					return err
				}
			}
			continue
		}
		if err := s.FeedByte(chunk[i], out); err != nil {
			return err
		}
		i++
	}
	return nil
}

// Finish flushes any truncated multi-byte sequence at EOF as a single U+FFFD replacement.
func (s *StreamSanitizer) Finish(out *coreio.BufWriter) error {
	if s.pendingLen > 0 {
		s.pendingLen = 0
		s.needTotal = 0
		return s.emitFFFD(out)
	}
	return nil
}

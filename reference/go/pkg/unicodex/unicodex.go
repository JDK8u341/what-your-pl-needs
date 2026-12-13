package unicodex

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// Range is a closed Unicode scalar interval [Lo, Hi].
type Range struct {
	Lo uint32
	Hi uint32
}

// InRanges checks membership in a sorted non-overlapping Range table in O(log R).
func InRanges(table []Range, cp uint32) bool {
	lo := 0
	hi := len(table) - 1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if cp < table[mid].Lo {
			hi = mid - 1
		} else if cp > table[mid].Hi {
			lo = mid + 1
		} else {
			return true
		}
	}
	return false
}

// Pinned Unicode 15.0.0 core property tables (strictly sorted, non-overlapping).

var controlRanges = []Range{
	{0x0000, 0x0009},
	{0x000B, 0x000C},
	{0x000E, 0x001F},
	{0x007F, 0x009F},
	{0x00AD, 0x00AD},
	{0x061C, 0x061C},
	{0x200B, 0x200B},
	{0x200E, 0x200F},
	{0x2028, 0x202E},
	{0x2060, 0x206F},
	{0xFEFF, 0xFEFF},
	{0xFFF0, 0xFFFB},
}

var extendRanges = []Range{
	{0x0300, 0x036F},
	{0x0591, 0x05BD},
	{0x05BF, 0x05BF},
	{0x05C1, 0x05C2},
	{0x05C4, 0x05C5},
	{0x05C7, 0x05C7},
	{0x0610, 0x061A},
	{0x064B, 0x065F},
	{0x0670, 0x0670},
	{0x093C, 0x093C},
	{0x0941, 0x0948},
	{0x094D, 0x094D},
	{0x0E31, 0x0E31},
	{0x0E34, 0x0E3A},
	{0x0E47, 0x0E4E},
	{0x1AB0, 0x1AFF},
	{0x1DC0, 0x1DFF},
	{0x200C, 0x200C},
	{0x20D0, 0x20FF},
	{0x3099, 0x309A},
	{0xFE00, 0xFE0F},
	{0xFE20, 0xFE2F},
	{0x1F3FB, 0x1F3FF},
	{0xE0020, 0xE007F},
	{0xE0100, 0xE01EF},
}

var spacingMarkRanges = []Range{
	{0x0903, 0x0903},
	{0x093B, 0x093B},
	{0x093E, 0x0940},
	{0x0949, 0x094C},
	{0x094E, 0x094F},
	{0x0982, 0x0983},
	{0x09BE, 0x09C0},
	{0x0BBE, 0x0BBF},
	{0x0BC1, 0x0BC2},
	{0x0BC6, 0x0BC8},
	{0x0BCA, 0x0BCC},
}

var prependRanges = []Range{
	{0x0600, 0x0605},
	{0x06DD, 0x06DD},
	{0x070F, 0x070F},
	{0x0890, 0x0891},
	{0x08E2, 0x08E2},
	{0x110BD, 0x110BD},
	{0x110CD, 0x110CD},
}

var extendedPictographicRanges = []Range{
	{0x00A9, 0x00A9},
	{0x00AE, 0x00AE},
	{0x203C, 0x203C},
	{0x2049, 0x2049},
	{0x2122, 0x2122},
	{0x2139, 0x2139},
	{0x2194, 0x2199},
	{0x21A9, 0x21AA},
	{0x231A, 0x231B},
	{0x2328, 0x2328},
	{0x23CF, 0x23CF},
	{0x23E9, 0x23F3},
	{0x23F8, 0x23FA},
	{0x24C2, 0x24C2},
	{0x25AA, 0x25AB},
	{0x25B6, 0x25B6},
	{0x25C0, 0x25C0},
	{0x25FB, 0x25FE},
	{0x2600, 0x27BF},
	{0x2934, 0x2935},
	{0x2B05, 0x2B07},
	{0x2B1B, 0x2B1C},
	{0x2B50, 0x2B50},
	{0x2B55, 0x2B55},
	{0x3030, 0x3030},
	{0x303D, 0x303D},
	{0x3297, 0x3297},
	{0x3299, 0x3299},
	{0x1F000, 0x1FAFF},
}

var emojiPresentationRanges = []Range{
	{0x231A, 0x231B},
	{0x23E9, 0x23EC},
	{0x23F0, 0x23F0},
	{0x23F3, 0x23F3},
	{0x25FD, 0x25FE},
	{0x2614, 0x2615},
	{0x2648, 0x2653},
	{0x267F, 0x267F},
	{0x2693, 0x2693},
	{0x26A1, 0x26A1},
	{0x26AA, 0x26AB},
	{0x26BD, 0x26BE},
	{0x26C4, 0x26C5},
	{0x26CE, 0x26CE},
	{0x26D4, 0x26D4},
	{0x26EA, 0x26EA},
	{0x26F2, 0x26F3},
	{0x26F5, 0x26F5},
	{0x26FA, 0x26FA},
	{0x26FD, 0x26FD},
	{0x2705, 0x2705},
	{0x270A, 0x270B},
	{0x2728, 0x2728},
	{0x274C, 0x274C},
	{0x274E, 0x274E},
	{0x2753, 0x2755},
	{0x2757, 0x2757},
	{0x2795, 0x2797},
	{0x27B0, 0x27B0},
	{0x27BF, 0x27BF},
	{0x2B1B, 0x2B1C},
	{0x2B50, 0x2B50},
	{0x2B55, 0x2B55},
	{0x1F004, 0x1F004},
	{0x1F0CF, 0x1F0CF},
	{0x1F18E, 0x1F18E},
	{0x1F191, 0x1F19A},
	{0x1F201, 0x1F201},
	{0x1F21A, 0x1F21A},
	{0x1F22F, 0x1F22F},
	{0x1F232, 0x1F236},
	{0x1F238, 0x1F23A},
	{0x1F250, 0x1F251},
	{0x1F300, 0x1F320},
	{0x1F32D, 0x1F335},
	{0x1F337, 0x1F37C},
	{0x1F37E, 0x1F393},
	{0x1F3A0, 0x1F3CA},
	{0x1F3CF, 0x1F3D3},
	{0x1F3E0, 0x1F3F0},
	{0x1F3F4, 0x1F3F4},
	{0x1F3F8, 0x1F43E},
	{0x1F440, 0x1F440},
	{0x1F442, 0x1F4FC},
	{0x1F4FF, 0x1F53D},
	{0x1F54B, 0x1F54E},
	{0x1F550, 0x1F567},
	{0x1F57A, 0x1F57A},
	{0x1F595, 0x1F596},
	{0x1F5A4, 0x1F5A4},
	{0x1F5FB, 0x1F64F},
	{0x1F680, 0x1F6C5},
	{0x1F6CC, 0x1F6CC},
	{0x1F6D0, 0x1F6D2},
	{0x1F6D5, 0x1F6D7},
	{0x1F6DC, 0x1F6DF},
	{0x1F6EB, 0x1F6EC},
	{0x1F6F4, 0x1F6FC},
	{0x1F7E0, 0x1F7EB},
	{0x1F7F0, 0x1F7F0},
	{0x1F90C, 0x1F93A},
	{0x1F93C, 0x1F945},
	{0x1F947, 0x1F9FF},
	{0x1FA70, 0x1FAFF},
}

var eastAsianWideRanges = []Range{
	{0x1100, 0x115F},
	{0x2E80, 0x303E},
	{0x3040, 0x30FF},
	{0x3105, 0x312F},
	{0x3131, 0x318E},
	{0x3190, 0x3247},
	{0x3250, 0x4DBF},
	{0x4E00, 0xA4C6},
	{0xA960, 0xA97C},
	{0xAC00, 0xD7A3},
	{0xF900, 0xFAFF},
	{0xFE10, 0xFE19},
	{0xFE30, 0xFE6B},
	{0xFF01, 0xFF60},
	{0xFFE0, 0xFFE6},
	{0x20000, 0x3FFFD},
}

// GbProp represents Unicode UAX #29 Grapheme_Cluster_Break properties.
type GbProp uint8

const (
	GbOther GbProp = iota
	GbCR
	GbLF
	GbControl
	GbExtend
	GbZWJ
	GbRI
	GbPrepend
	GbSpacingMark
	GbL
	GbV
	GbT
	GbLV
	GbLVT
)

// ClassifyGB classifies cp into its UAX #29 Grapheme_Cluster_Break property.
func ClassifyGB(cp uint32) GbProp {
	if cp <= 0x7F {
		if cp == 0x0D {
			return GbCR
		}
		if cp == 0x0A {
			return GbLF
		}
		if cp < 0x20 || cp == 0x7F {
			return GbControl
		}
		return GbOther
	}
	if cp == 0x200D {
		return GbZWJ
	}
	if cp >= 0x1F1E6 && cp <= 0x1F1FF {
		return GbRI
	}
	if cp >= 0xAC00 && cp <= 0xD7A3 {
		if (cp-0xAC00)%28 == 0 {
			return GbLV
		}
		return GbLVT
	}
	if (cp >= 0x1100 && cp <= 0x115F) || (cp >= 0xA960 && cp <= 0xA97C) {
		return GbL
	}
	if (cp >= 0x1160 && cp <= 0x11A7) || (cp >= 0xD7B0 && cp <= 0xD7C6) {
		return GbV
	}
	if (cp >= 0x11A8 && cp <= 0x11FF) || (cp >= 0xD7CB && cp <= 0xD7FB) {
		return GbT
	}
	if InRanges(extendRanges, cp) {
		return GbExtend
	}
	if InRanges(controlRanges, cp) {
		return GbControl
	}
	if InRanges(spacingMarkRanges, cp) {
		return GbSpacingMark
	}
	if InRanges(prependRanges, cp) {
		return GbPrepend
	}
	return GbOther
}

// IsExtendedPictographic reports whether cp has the Unicode 15.0.0 Extended_Pictographic property.
func IsExtendedPictographic(cp uint32) bool {
	if cp < 0x00A9 {
		return false
	}
	return InRanges(extendedPictographicRanges, cp)
}

type gbState struct {
	prevProp  GbProp
	riOdd     bool
	extPicSeq uint8 // 0=none, 1=ExtPic+Extend*, 2=ExtPic+Extend*+ZWJ
}

func initGBState(firstCP uint32) gbState {
	p := ClassifyGB(firstCP)
	var pic uint8
	if IsExtendedPictographic(firstCP) {
		pic = 1
	}
	return gbState{
		prevProp:  p,
		riOdd:     p == GbRI,
		extPicSeq: pic,
	}
}

func shouldBreak(st gbState, nextCP uint32) (bool, gbState) {
	p := st.prevProp
	q := ClassifyGB(nextCP)
	qPic := IsExtendedPictographic(nextCP)

	brk := true
	switch {
	case p == GbCR && q == GbLF: // GB3
		brk = false
	case p == GbControl || p == GbCR || p == GbLF: // GB4
		brk = true
	case q == GbControl || q == GbCR || q == GbLF: // GB5
		brk = true
	case p == GbL && (q == GbL || q == GbV || q == GbLV || q == GbLVT): // GB6
		brk = false
	case (p == GbLV || p == GbV) && (q == GbV || q == GbT): // GB7
		brk = false
	case (p == GbLVT || p == GbT) && q == GbT: // GB8
		brk = false
	case q == GbExtend || q == GbZWJ: // GB9
		brk = false
	case q == GbSpacingMark: // GB9a
		brk = false
	case p == GbPrepend: // GB9b
		brk = false
	case st.extPicSeq == 2 && qPic: // GB11
		brk = false
	case p == GbRI && q == GbRI && st.riOdd: // GB12/GB13
		brk = false
	}

	nextRI := false
	if q == GbRI {
		if brk {
			nextRI = true
		} else {
			nextRI = !st.riOdd
		}
	}

	var nextPic uint8
	if qPic {
		nextPic = 1
	} else if st.extPicSeq == 1 && q == GbExtend {
		nextPic = 1
	} else if st.extPicSeq == 1 && q == GbZWJ {
		nextPic = 2
	}

	return brk, gbState{
		prevProp:  q,
		riOdd:     nextRI,
		extPicSeq: nextPic,
	}
}

// NextGrapheme returns the first Extended Grapheme Cluster in b and the remaining suffix.
func NextGrapheme(b []byte) (cluster []byte, rest []byte) {
	if len(b) == 0 {
		return nil, nil
	}
	cp0, w0, _ := utf8x.DecodeNext(b)
	if w0 == 0 {
		return nil, nil
	}
	pos := w0
	// Fast path for printable ASCII followed by printable ASCII.
	if cp0 >= 0x20 && cp0 <= 0x7E && pos < len(b) && b[pos] >= 0x20 && b[pos] <= 0x7E {
		return b[:pos], b[pos:]
	}

	st := initGBState(cp0)
	for pos < len(b) {
		cp, w, _ := utf8x.DecodeNext(b[pos:])
		if w == 0 {
			break
		}
		brk, nextSt := shouldBreak(st, cp)
		if brk {
			break
		}
		st = nextSt
		pos += w
	}
	return b[:pos], b[pos:]
}

// GraphemeSpan records one cluster's byte range and display width.
type GraphemeSpan struct {
	Start int
	End   int
	Width int
}

// Graphemes segments s into Extended Grapheme Clusters.
func Graphemes(s string) []string {
	// Keep explicit DAG reference to #01 coreio and #12 clispec.
	_ = coreio.DefaultBufSize
	_ = clispec.FlagSpec{}

	b := []byte(s)
	var out []string
	for len(b) > 0 {
		c, rest := NextGrapheme(b)
		out = append(out, string(c))
		b = rest
	}
	return out
}

// GraphemeWidth returns the pinned Unicode 15.0.0 terminal display width (0, 1, or 2)
// of a single Extended Grapheme Cluster.
func GraphemeWidth(cluster []byte) int {
	if len(cluster) == 0 {
		return 0
	}
	// Fast path for single ASCII byte.
	if len(cluster) == 1 && cluster[0] <= 0x7F {
		if cluster[0] < 0x20 || cluster[0] == 0x7F {
			return 0
		}
		return 1
	}

	firstCP, _, _ := utf8x.DecodeNext(cluster)
	firstProp := ClassifyGB(firstCP)

	// Rule 1: Controls / CRLF -> 0.
	if firstProp == GbCR || firstProp == GbLF || firstProp == GbControl {
		return 0
	}

	// Scan all scalars in the cluster once.
	riCount := 0
	hasVS16 := false
	hasVS15 := false
	hasZWJ := false
	hasExtPic := false
	hasBase := false
	var baseCP uint32
	var baseProp GbProp

	for pos := 0; pos < len(cluster); {
		cp, w, _ := utf8x.DecodeNext(cluster[pos:])
		if w == 0 {
			break
		}
		pos += w
		prop := ClassifyGB(cp)
		if prop == GbRI {
			riCount++
		}
		if cp == 0xFE0F {
			hasVS16 = true
		}
		if cp == 0xFE0E {
			hasVS15 = true
		}
		if cp == 0x200D {
			hasZWJ = true
		}
		if IsExtendedPictographic(cp) {
			hasExtPic = true
		}
		if !hasBase && prop != GbPrepend && prop != GbExtend && prop != GbZWJ {
			hasBase = true
			baseCP = cp
			baseProp = prop
		}
	}

	// Rule 2: Regional Indicator Pair -> 2; single RI -> 1.
	if firstProp == GbRI {
		if riCount == 2 {
			return 2
		}
		return 1
	}

	// Rule 3: Emoji / Extended_Pictographic Cluster.
	if hasExtPic {
		if hasVS16 {
			return 2
		}
		if hasVS15 {
			return 1
		}
		if hasZWJ || InRanges(emojiPresentationRanges, firstCP) {
			return 2
		}
		return 1
	}

	// Rule 4: General Grapheme Cluster.
	if !hasBase {
		return 0
	}
	if InRanges(eastAsianWideRanges, baseCP) {
		return 2
	}
	if baseProp == GbControl || baseProp == GbExtend || baseProp == GbZWJ || baseProp == GbV || baseProp == GbT {
		return 0
	}
	return 1
}

// StringWidth returns the total display column width of UTF-8 string s.
func StringWidth(s string) int {
	total := 0
	b := []byte(s)
	for len(b) > 0 {
		c, rest := NextGrapheme(b)
		total += GraphemeWidth(c)
		b = rest
	}
	return total
}

// LineMetrics computes (displayWidth, graphemeCount, codepointCount, byteCount) for line.
func LineMetrics(line []byte) (dispWidth, graphemes, codepoints, byteCount int) {
	byteCount = len(line)
	b := line
	for len(b) > 0 {
		c, rest := NextGrapheme(b)
		graphemes++
		dispWidth += GraphemeWidth(c)
		codepoints += utf8x.RuneCount(c)
		b = rest
	}
	return dispWidth, graphemes, codepoints, byteCount
}

// Truncate truncates a single line to at most cols display columns using ellipsis if exceeded.
func Truncate(line string, cols int, ellipsis string) string {
	if cols <= 0 {
		return ""
	}
	if StringWidth(line) <= cols {
		return line
	}
	ew := StringWidth(ellipsis)
	if ew > cols {
		return takePrefixWidth(ellipsis, cols)
	}
	return takePrefixWidth(line, cols-ew) + ellipsis
}

func takePrefixWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	b := []byte(s)
	used := 0
	end := 0
	for len(b) > 0 {
		c, rest := NextGrapheme(b)
		w := GraphemeWidth(c)
		if used+w > maxW {
			break
		}
		used += w
		end += len(c)
		b = rest
	}
	return s[:end]
}

// Wrap wraps a single input line to at most cols display columns (greedy word + grapheme wrap).
func Wrap(line string, cols int) []string {
	if cols < 1 {
		cols = 1
	}
	if len(line) == 0 {
		return []string{""}
	}

	// Split line into non-space words on runs of ASCII space ' '.
	var words []string
	pos := 0
	for pos < len(line) {
		for pos < len(line) && line[pos] == ' ' {
			pos++
		}
		if pos >= len(line) {
			break
		}
		start := pos
		for pos < len(line) && line[pos] != ' ' {
			pos++
		}
		words = append(words, line[start:pos])
	}
	if len(words) == 0 {
		return []string{""}
	}

	var out []string
	var cur []byte
	curW := 0

	flushCur := func() {
		out = append(out, string(cur))
		cur = cur[:0]
		curW = 0
	}

	for _, word := range words {
		ww := StringWidth(word)
		if curW == 0 {
			if ww <= cols {
				cur = append(cur, word...)
				curW = ww
				continue
			}
		} else {
			if curW+1+ww <= cols {
				cur = append(cur, ' ')
				cur = append(cur, word...)
				curW += 1 + ww
				continue
			}
			flushCur()
			if ww <= cols {
				cur = append(cur, word...)
				curW = ww
				continue
			}
		}

		// Word exceeds cols: hard-break strictly between Extended Grapheme Clusters.
		wb := []byte(word)
		for len(wb) > 0 {
			c, rest := NextGrapheme(wb)
			cw := GraphemeWidth(c)
			if curW > 0 && curW+cw > cols {
				flushCur()
			}
			cur = append(cur, c...)
			curW += cw
			if curW >= cols && len(rest) > 0 {
				flushCur()
			}
			wb = rest
		}
	}
	if curW > 0 || len(cur) > 0 || len(out) == 0 {
		flushCur()
	}
	return out
}

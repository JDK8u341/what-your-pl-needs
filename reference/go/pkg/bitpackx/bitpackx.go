package bitpackx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

func init() {
	// Keep explicit DAG references to #05 mapx, #06 sortx, #12 clispec, #21 binx.
	_ = mapx.HashString64("")
	var d []int
	sortx.SortStable(d, func(a, b int) int { return a - b })
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower
}

// ---------- Unaligned LSB Bitstream (RFC 1951 DEFLATE bit order) ----------

// LSBWriter packs arbitrary-width values bit-0 upward into bytes.
type LSBWriter struct {
	bw     *coreio.BufWriter
	bitBuf uint64
	bits   uint
}

func NewLSBWriter(bw *coreio.BufWriter) *LSBWriter {
	return &LSBWriter{bw: bw}
}

func (w *LSBWriter) WriteBits(val uint32, n uint) error {
	if n == 0 {
		return nil
	}
	w.bitBuf |= (uint64(val) & ((uint64(1) << n) - 1)) << w.bits
	w.bits += n
	for w.bits >= 8 {
		if err := w.bw.WriteByte(byte(w.bitBuf)); err != nil {
			return err
		}
		w.bitBuf >>= 8
		w.bits -= 8
	}
	return nil
}

// AlignByte zero-pads any partial byte and flushes it into the underlying writer.
func (w *LSBWriter) AlignByte() error {
	if w.bits > 0 {
		if err := w.bw.WriteByte(byte(w.bitBuf)); err != nil {
			return err
		}
		w.bitBuf = 0
		w.bits = 0
	}
	return nil
}

// WriteAlignedBytes writes raw bytes assuming the stream is already byte-aligned.
func (w *LSBWriter) WriteAlignedBytes(p []byte) error {
	if err := w.AlignByte(); err != nil {
		return err
	}
	return w.bw.WriteBytes(p)
}

func (w *LSBWriter) Flush() error {
	if err := w.AlignByte(); err != nil {
		return err
	}
	return w.bw.Flush()
}

// LSBReader reads arbitrary-width values bit-0 upward from bytes without losing
// buffered trailer bytes across byte-alignment boundaries.
type LSBReader struct {
	br     *coreio.BufReader
	bitBuf uint64
	bits   uint
}

func NewLSBReader(br *coreio.BufReader) *LSBReader {
	return &LSBReader{br: br}
}

func (r *LSBReader) ensureBits(n uint) error {
	for r.bits < n {
		b, err := r.br.ReadByte()
		if err != nil {
			return err
		}
		r.bitBuf |= uint64(b) << r.bits
		r.bits += 8
	}
	return nil
}

func (r *LSBReader) ReadBits(n uint) (uint32, error) {
	if n == 0 {
		return 0, nil
	}
	if err := r.ensureBits(n); err != nil {
		return 0, err
	}
	val := uint32(r.bitBuf & ((uint64(1) << n) - 1))
	r.bitBuf >>= n
	r.bits -= n
	return val, nil
}

// ReadBit reads a single LSB-order bit.
func (r *LSBReader) ReadBit() (uint32, error) {
	if r.bits == 0 {
		b, err := r.br.ReadByte()
		if err != nil {
			return 0, err
		}
		r.bitBuf = uint64(b)
		r.bits = 8
	}
	v := uint32(r.bitBuf & 1)
	r.bitBuf >>= 1
	r.bits--
	return v, nil
}

// AlignByte discards the remaining partial-byte bits (bits % 8), preserving any full bytes.
func (r *LSBReader) AlignByte() {
	rem := r.bits & 7
	if rem > 0 {
		r.bitBuf >>= rem
		r.bits -= rem
	}
}

// ReadAlignedByte reads the next full byte (draining buffered bytes before underlying br).
func (r *LSBReader) ReadAlignedByte() (byte, error) {
	r.AlignByte()
	if r.bits >= 8 {
		b := byte(r.bitBuf)
		r.bitBuf >>= 8
		r.bits -= 8
		return b, nil
	}
	return r.br.ReadByte()
}

// PeekAlignedByte peeks the next full byte without consuming it.
func (r *LSBReader) PeekAlignedByte() (byte, error) {
	r.AlignByte()
	if r.bits >= 8 {
		return byte(r.bitBuf), nil
	}
	return r.br.PeekByte()
}

// ReadAlignedBytes fills dst completely from byte-aligned input.
func (r *LSBReader) ReadAlignedBytes(dst []byte) error {
	r.AlignByte()
	pos := 0
	for pos < len(dst) && r.bits >= 8 {
		dst[pos] = byte(r.bitBuf)
		r.bitBuf >>= 8
		r.bits -= 8
		pos++
	}
	for pos < len(dst) {
		n, err := r.br.ReadChunk(dst[pos:])
		pos += n
		if err != nil {
			if err == io.EOF && pos == len(dst) {
				return nil
			}
			return err
		}
	}
	return nil
}

// ---------- Unaligned MSB Bitstream ----------

// MSBWriter packs arbitrary-width values bit-7 downward into bytes.
type MSBWriter struct {
	bw     *coreio.BufWriter
	bitBuf uint64
	bits   uint
}

func NewMSBWriter(bw *coreio.BufWriter) *MSBWriter {
	return &MSBWriter{bw: bw}
}

func (w *MSBWriter) WriteBits(val uint32, n uint) error {
	if n == 0 {
		return nil
	}
	mask := (uint64(1) << n) - 1
	w.bitBuf = (w.bitBuf << n) | (uint64(val) & mask)
	w.bits += n
	for w.bits >= 8 {
		w.bits -= 8
		if err := w.bw.WriteByte(byte(w.bitBuf >> w.bits)); err != nil {
			return err
		}
	}
	if w.bits == 0 {
		w.bitBuf = 0
	} else {
		w.bitBuf &= (uint64(1) << w.bits) - 1
	}
	return nil
}

func (w *MSBWriter) AlignByte() error {
	if w.bits > 0 {
		b := byte(w.bitBuf << (8 - w.bits))
		if err := w.bw.WriteByte(b); err != nil {
			return err
		}
		w.bitBuf = 0
		w.bits = 0
	}
	return nil
}

func (w *MSBWriter) Flush() error {
	if err := w.AlignByte(); err != nil {
		return err
	}
	return w.bw.Flush()
}

// MSBReader reads arbitrary-width values bit-7 downward from bytes.
type MSBReader struct {
	br     *coreio.BufReader
	bitBuf uint64
	bits   uint
}

func NewMSBReader(br *coreio.BufReader) *MSBReader {
	return &MSBReader{br: br}
}

func (r *MSBReader) ReadBits(n uint) (uint32, error) {
	if n == 0 {
		return 0, nil
	}
	for r.bits < n {
		b, err := r.br.ReadByte()
		if err != nil {
			return 0, err
		}
		r.bitBuf = (r.bitBuf << 8) | uint64(b)
		r.bits += 8
	}
	r.bits -= n
	val := uint32((r.bitBuf >> r.bits) & ((uint64(1) << n) - 1))
	if r.bits == 0 {
		r.bitBuf = 0
	} else {
		r.bitBuf &= (uint64(1) << r.bits) - 1
	}
	return val, nil
}

func (r *MSBReader) ReadBit() (uint32, error) {
	if r.bits == 0 {
		b, err := r.br.ReadByte()
		if err != nil {
			return 0, err
		}
		r.bitBuf = uint64(b)
		r.bits = 8
	}
	r.bits--
	v := uint32((r.bitBuf >> r.bits) & 1)
	if r.bits == 0 {
		r.bitBuf = 0
	} else {
		r.bitBuf &= (uint64(1) << r.bits) - 1
	}
	return v, nil
}

// RemainingBitsZero verifies that any remaining padding bits in the final byte are zero
// and that no excess unread bytes remain in the stream.
func (r *MSBReader) VerifyCleanEOF() error {
	if r.bits > 0 {
		if (r.bitBuf & ((uint64(1) << r.bits) - 1)) != 0 {
			return errors.New("bitpackx: non-zero trailing padding bits")
		}
		r.bitBuf = 0
		r.bits = 0
	}
	_, err := r.br.ReadByte()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("bitpackx: unexpected trailing bytes after bitstream")
}

// ---------- LEB128 & ZigZag Varint Codecs (Wasm 1.0 §5.2.2 strict) ----------

func ZigZag32Encode(n int32) uint32 {
	if n >= 0 {
		return uint32(n) << 1
	}
	return (uint32(-(n + 1)) << 1) | 1
}

func ZigZag32Decode(u uint32) int32 {
	if (u & 1) == 0 {
		return int32(u >> 1)
	}
	return -int32(u>>1) - 1
}

func ZigZag64Encode(n int64) uint64 {
	if n >= 0 {
		return uint64(n) << 1
	}
	return (uint64(-(n + 1)) << 1) | 1
}

func ZigZag64Decode(u uint64) int64 {
	if (u & 1) == 0 {
		return int64(u >> 1)
	}
	return -int64(u>>1) - 1
}

func EncodeULEB128(dst []byte, u uint64) []byte {
	for {
		b := byte(u & 0x7F)
		u >>= 7
		if u != 0 {
			dst = append(dst, b|0x80)
		} else {
			dst = append(dst, b)
			return dst
		}
	}
}

func EncodeSLEB128(dst []byte, n int64) []byte {
	for {
		b := byte(n & 0x7F)
		n >>= 7 // Go arithmetic right shift on signed int64
		done := (n == 0 && (b&0x40) == 0) || (n == -1 && (b&0x40) != 0)
		if done {
			dst = append(dst, b)
			return dst
		}
		dst = append(dst, b|0x80)
	}
}

func DecodeULEB32(data []byte, pos int) (uint32, int, error) {
	var result uint32
	var shift uint
	for count := 1; count <= 5; count++ {
		if pos >= len(data) {
			return 0, pos, errors.New("bitpackx: truncated ULEB32")
		}
		b := data[pos]
		pos++
		if count == 5 && b >= 0x10 {
			return 0, pos, errors.New("bitpackx: overlong or invalid 5th byte in ULEB32")
		}
		result |= uint32(b&0x7F) << shift
		if (b & 0x80) == 0 {
			return result, pos, nil
		}
		shift += 7
	}
	return 0, pos, errors.New("bitpackx: ULEB32 exceeds 5 bytes")
}

func DecodeSLEB32(data []byte, pos int) (int32, int, error) {
	var result uint32
	var shift uint
	for count := 1; count <= 5; count++ {
		if pos >= len(data) {
			return 0, pos, errors.New("bitpackx: truncated SLEB32")
		}
		b := data[pos]
		pos++
		if count == 5 {
			// Valid 5th byte: 0x00..0x07 (non-negative) or 0x78..0x7F (negative).
			if !((b <= 0x07) || (b >= 0x78 && b <= 0x7F)) {
				return 0, pos, errors.New("bitpackx: overlong or invalid 5th byte in SLEB32")
			}
		}
		result |= uint32(b&0x7F) << shift
		shift += 7
		if (b & 0x80) == 0 {
			if shift < 32 && (b&0x40) != 0 {
				result |= ^uint32(0) << shift
			}
			return int32(result), pos, nil
		}
	}
	return 0, pos, errors.New("bitpackx: SLEB32 exceeds 5 bytes")
}

func DecodeULEB64(data []byte, pos int) (uint64, int, error) {
	var result uint64
	var shift uint
	for count := 1; count <= 10; count++ {
		if pos >= len(data) {
			return 0, pos, errors.New("bitpackx: truncated ULEB64")
		}
		b := data[pos]
		pos++
		if count == 10 && b != 0x00 && b != 0x01 {
			return 0, pos, errors.New("bitpackx: overlong or invalid 10th byte in ULEB64")
		}
		result |= uint64(b&0x7F) << shift
		if (b & 0x80) == 0 {
			return result, pos, nil
		}
		shift += 7
	}
	return 0, pos, errors.New("bitpackx: ULEB64 exceeds 10 bytes")
}

func DecodeSLEB64(data []byte, pos int) (int64, int, error) {
	var result uint64
	var shift uint
	for count := 1; count <= 10; count++ {
		if pos >= len(data) {
			return 0, pos, errors.New("bitpackx: truncated SLEB64")
		}
		b := data[pos]
		pos++
		if count == 10 && b != 0x00 && b != 0x7F {
			return 0, pos, errors.New("bitpackx: overlong or invalid 10th byte in SLEB64")
		}
		result |= uint64(b&0x7F) << shift
		shift += 7
		if (b & 0x80) == 0 {
			if shift < 64 && (b&0x40) != 0 {
				result |= ^uint64(0) << shift
			}
			return int64(result), pos, nil
		}
	}
	return 0, pos, errors.New("bitpackx: SLEB64 exceeds 10 bytes")
}

// ---------- Clean-Room Binary Min-Heap Priority Queue ----------

// MinHeap is a generic 0-indexed binary min-heap (no container/heap).
type MinHeap[T any] struct {
	items []T
	less  func(a, b T) bool
}

func NewMinHeap[T any](less func(a, b T) bool) *MinHeap[T] {
	return &MinHeap[T]{less: less}
}

func (h *MinHeap[T]) Len() int { return len(h.items) }

func (h *MinHeap[T]) Peek() T { return h.items[0] }

func (h *MinHeap[T]) Push(x T) {
	h.items = append(h.items, x)
	i := len(h.items) - 1
	for i > 0 {
		p := (i - 1) / 2
		if h.less(h.items[i], h.items[p]) {
			h.items[i], h.items[p] = h.items[p], h.items[i]
			i = p
		} else {
			break
		}
	}
}

func (h *MinHeap[T]) Pop() T {
	top := h.items[0]
	lastIdx := len(h.items) - 1
	last := h.items[lastIdx]
	var zero T
	h.items[lastIdx] = zero
	h.items = h.items[:lastIdx]
	if len(h.items) > 0 {
		h.items[0] = last
		i := 0
		n := len(h.items)
		for {
			l := 2*i + 1
			r := 2*i + 2
			best := i
			if l < n && h.less(h.items[l], h.items[best]) {
				best = l
			}
			if r < n && h.less(h.items[r], h.items[best]) {
				best = r
			}
			if best == i {
				break
			}
			h.items[i], h.items[best] = h.items[best], h.items[i]
			i = best
		}
	}
	return top
}

// ---------- RFC 1951 §3.2.2 Canonical Huffman & Length-Limited Builder ----------

// BitReverse reverses the lowest `bits` bits of code (for DEFLATE LSB-first Huffman codes).
func BitReverse(code uint32, bits uint) uint32 {
	var rev uint32
	for i := uint(0); i < bits; i++ {
		rev = (rev << 1) | (code & 1)
		code >>= 1
	}
	return rev
}

// BuildCanonicalCodes validates code lengths against the Kraft inequality and assigns
// RFC 1951 §3.2.2 canonical MSB-first codes.
func BuildCanonicalCodes(lengths []uint8, maxBits int) ([]uint32, error) {
	if maxBits < 1 || maxBits > 15 {
		return nil, errors.New("bitpackx: maxBits must be in [1..15]")
	}
	var blCount [16]uint32
	var kraft uint32
	limit := uint32(1) << uint(maxBits)
	for _, L := range lengths {
		if int(L) > maxBits {
			return nil, errors.New("bitpackx: Huffman code length exceeds maxBits")
		}
		if L > 0 {
			blCount[L]++
			kraft += uint32(1) << uint(maxBits-int(L))
		}
	}
	if kraft > limit {
		return nil, errors.New("bitpackx: over-subscribed Huffman code lengths (Kraft sum > 1)")
	}

	var nextCode [16]uint32
	var code uint32
	for bits := 1; bits <= maxBits; bits++ {
		code = (code + blCount[bits-1]) << 1
		nextCode[bits] = code
	}

	codes := make([]uint32, len(lengths))
	for sym, L := range lengths {
		if L > 0 {
			codes[sym] = nextCode[L]
			nextCode[L]++
		}
	}
	return codes, nil
}

// BuildLengthLimitedLengths builds deterministic canonical Huffman code lengths <= maxBits
// from symbol frequencies using our clean-room MinHeap. Handles 0-symbol and 1-symbol edge cases.
func BuildLengthLimitedLengths(freqs []uint64, maxBits int) []uint8 {
	n := len(freqs)
	lengths := make([]uint8, n)

	activeCount := 0
	onlySym := -1
	for i, f := range freqs {
		if f > 0 {
			activeCount++
			onlySym = i
		}
	}
	if activeCount == 0 {
		return lengths
	}
	if activeCount == 1 {
		lengths[onlySym] = 1
		return lengths
	}

	type hNode struct {
		freq   uint64
		minSym int
		sym    int // >= 0 for leaf, -1 for internal
		left   int
		right  int
	}
	nodes := make([]hNode, 0, 2*activeCount)
	heap := NewMinHeap[int](func(a, b int) bool {
		if nodes[a].freq != nodes[b].freq {
			return nodes[a].freq < nodes[b].freq
		}
		return nodes[a].minSym < nodes[b].minSym
	})
	for i, f := range freqs {
		if f > 0 {
			id := len(nodes)
			nodes = append(nodes, hNode{freq: f, minSym: i, sym: i, left: -1, right: -1})
			heap.Push(id)
		}
	}
	for heap.Len() > 1 {
		a := heap.Pop()
		b := heap.Pop()
		minS := nodes[a].minSym
		if nodes[b].minSym < minS {
			minS = nodes[b].minSym
		}
		id := len(nodes)
		nodes = append(nodes, hNode{
			freq:   nodes[a].freq + nodes[b].freq,
			minSym: minS,
			sym:    -1,
			left:   a,
			right:  b,
		})
		heap.Push(id)
	}
	root := heap.Pop()

	// Walk tree iteratively to compute raw depths.
	type stackItem struct {
		id    int
		depth int
	}
	rawDepth := make([]int, n)
	stack := []stackItem{{id: root, depth: 0}}
	needClamp := false
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nd := nodes[top.id]
		if nd.sym >= 0 {
			rawDepth[nd.sym] = top.depth
			if top.depth > maxBits {
				needClamp = true
			}
		} else {
			stack = append(stack, stackItem{id: nd.left, depth: top.depth + 1})
			stack = append(stack, stackItem{id: nd.right, depth: top.depth + 1})
		}
	}

	if !needClamp {
		for i, d := range rawDepth {
			lengths[i] = uint8(d)
		}
		return lengths
	}

	// Clamp depths > maxBits down to maxBits and rebalance Kraft sum to == 2^maxBits.
	for i, d := range rawDepth {
		if d > maxBits {
			lengths[i] = uint8(maxBits)
		} else {
			lengths[i] = uint8(d)
		}
	}

	target := uint32(1) << uint(maxBits)
	var kraft uint32
	for _, L := range lengths {
		if L > 0 {
			kraft += uint32(1) << uint(maxBits-int(L))
		}
	}

	// Reduce Kraft sum by lengthening the deepest symbol with L < maxBits (preferring lowest freq).
	for kraft > target {
		bestSym := -1
		for sym, L := range lengths {
			if L > 0 && int(L) < maxBits {
				if bestSym < 0 ||
					L > lengths[bestSym] ||
					(L == lengths[bestSym] && freqs[sym] < freqs[bestSym]) {
					bestSym = sym
				}
			}
		}
		if bestSym < 0 {
			break
		}
		oldL := int(lengths[bestSym])
		lengths[bestSym] = uint8(oldL + 1)
		kraft -= uint32(1) << uint(maxBits-(oldL+1))
	}

	// Tighten any remaining underflow by shortening highest-frequency eligible symbols.
	for kraft < target {
		bestSym := -1
		for sym, L := range lengths {
			if L > 1 {
				gain := uint32(1) << uint(maxBits-int(L))
				if kraft+gain <= target {
					if bestSym < 0 || freqs[sym] > freqs[bestSym] {
						bestSym = sym
					}
				}
			}
		}
		if bestSym < 0 {
			break
		}
		oldL := int(lengths[bestSym])
		lengths[bestSym] = uint8(oldL - 1)
		kraft += uint32(1) << uint(maxBits-oldL)
	}
	return lengths
}

// HuffmanDecoder decodes canonical Huffman symbols cleanly in MSB-first or LSB-first streams.
type HuffmanDecoder struct {
	maxBits   int
	count     [16]int
	firstCode [16]uint32
	firstSym  [16]int
	symbols   []uint16
}

// NewHuffmanDecoder constructs a canonical HuffmanDecoder from lengths[sym] (maxBits <= 15).
func NewHuffmanDecoder(lengths []uint8, maxBits int) (*HuffmanDecoder, error) {
	if _, err := BuildCanonicalCodes(lengths, maxBits); err != nil {
		return nil, err
	}
	d := &HuffmanDecoder{maxBits: maxBits}
	total := 0
	for _, L := range lengths {
		if L > 0 {
			d.count[L]++
			total++
		}
	}
	d.symbols = make([]uint16, total)

	var offs [16]int
	curOff := 0
	var code uint32
	for bits := 1; bits <= maxBits; bits++ {
		code = (code + uint32(d.count[bits-1])) << 1
		d.firstCode[bits] = code
		d.firstSym[bits] = curOff
		offs[bits] = curOff
		curOff += d.count[bits]
	}

	for sym, L := range lengths {
		if L > 0 {
			d.symbols[offs[L]] = uint16(sym)
			offs[L]++
		}
	}
	return d, nil
}

// DecodeMSB decodes one symbol from an MSB-first bitstream.
func (d *HuffmanDecoder) DecodeMSB(r *MSBReader) (uint16, error) {
	var code uint32
	for bits := 1; bits <= d.maxBits; bits++ {
		bit, err := r.ReadBit()
		if err != nil {
			return 0, err
		}
		code = (code << 1) | bit
		cnt := uint32(d.count[bits])
		if cnt > 0 && code >= d.firstCode[bits] && code < d.firstCode[bits]+cnt {
			return d.symbols[d.firstSym[bits]+int(code-d.firstCode[bits])], nil
		}
	}
	return 0, errors.New("bitpackx: invalid canonical Huffman code in MSB stream")
}

// DecodeLSB decodes one RFC 1951 Huffman symbol (MSB-first code packed into LSB-first stream).
func (d *HuffmanDecoder) DecodeLSB(r *LSBReader) (uint16, error) {
	var code uint32
	for bits := 1; bits <= d.maxBits; bits++ {
		bit, err := r.ReadBit()
		if err != nil {
			return 0, err
		}
		code = (code << 1) | bit
		cnt := uint32(d.count[bits])
		if cnt > 0 && code >= d.firstCode[bits] && code < d.firstCode[bits]+cnt {
			return d.symbols[d.firstSym[bits]+int(code-d.firstCode[bits])], nil
		}
	}
	return 0, errors.New("bitpackx: invalid canonical Huffman code in LSB stream")
}

// ---------- HUF1 Binary Container ----------

// EncodeHUF1 compresses src into the self-contained HUF1 canonical Huffman container.
func EncodeHUF1(src []byte, bw *coreio.BufWriter) error {
	var hdr [12]byte
	hdr[0], hdr[1], hdr[2], hdr[3] = 'H', 'U', 'F', '1'
	origLen := uint64(len(src))
	for i := 0; i < 8; i++ {
		hdr[4+i] = byte(origLen >> uint(8*i))
	}
	if err := bw.WriteBytes(hdr[:]); err != nil {
		return err
	}
	if origLen == 0 {
		return bw.Flush()
	}

	var freqs [256]uint64
	for i := 0; i < len(src); i++ {
		freqs[src[i]]++
	}
	lengths := BuildLengthLimitedLengths(freqs[:], 15)
	codes, err := BuildCanonicalCodes(lengths, 15)
	if err != nil {
		return err
	}
	if err := bw.WriteBytes(lengths); err != nil {
		return err
	}
	mw := NewMSBWriter(bw)
	for i := 0; i < len(src); i++ {
		b := src[i]
		if err := mw.WriteBits(codes[b], uint(lengths[b])); err != nil {
			return err
		}
	}
	return mw.Flush()
}

// DecodeHUF1 decompresses a HUF1 container from br directly into bw.
func DecodeHUF1(br *coreio.BufReader, bw *coreio.BufWriter) error {
	var hdr [12]byte
	got := 0
	for got < 12 {
		n, err := br.ReadChunk(hdr[got:])
		got += n
		if err != nil {
			if err == io.EOF && got == 12 {
				break
			}
			return errors.New("bitpackx: truncated HUF1 header")
		}
	}
	if hdr[0] != 'H' || hdr[1] != 'U' || hdr[2] != 'F' || hdr[3] != '1' {
		return errors.New("bitpackx: bad HUF1 magic")
	}
	var origLen uint64
	for i := 0; i < 8; i++ {
		origLen |= uint64(hdr[4+i]) << uint(8*i)
	}
	if origLen == 0 {
		if _, err := br.ReadByte(); err != io.EOF {
			return errors.New("bitpackx: trailing bytes after empty HUF1 container")
		}
		return bw.Flush()
	}

	var lengths [256]uint8
	got = 0
	for got < 256 {
		n, err := br.ReadChunk(lengths[got:])
		got += n
		if err != nil {
			if err == io.EOF && got == 256 {
				break
			}
			return errors.New("bitpackx: truncated HUF1 code length table")
		}
	}
	active := 0
	for _, L := range lengths {
		if L > 15 {
			return errors.New("bitpackx: HUF1 code length > 15")
		}
		if L > 0 {
			active++
		}
	}
	if active == 0 {
		return errors.New("bitpackx: HUF1 non-empty payload has zero active symbols")
	}
	dec, err := NewHuffmanDecoder(lengths[:], 15)
	if err != nil {
		return err
	}

	mr := NewMSBReader(br)
	for i := uint64(0); i < origLen; i++ {
		sym, derr := dec.DecodeMSB(mr)
		if derr != nil {
			return derr
		}
		if err := bw.WriteByte(byte(sym)); err != nil {
			return err
		}
	}
	if err := mr.VerifyCleanEOF(); err != nil {
		return err
	}
	return bw.Flush()
}

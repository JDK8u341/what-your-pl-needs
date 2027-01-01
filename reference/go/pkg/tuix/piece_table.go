package tuix

import (
	"bytes"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
)

// BufferSource identifies which backing arena a Piece references.
type BufferSource uint8

const (
	SourceOriginal BufferSource = iota
	SourceAdd
)

// Piece describes a contiguous span inside either the immutable original buffer or append-only add buffer.
type Piece struct {
	Source BufferSource
	Start  int
	Length int
	LFCnt  int
}

// UndoOp records a reversible byte-range edit for multi-level Undo/Redo.
type UndoOp struct {
	IsInsert bool
	BytePos  int
	Data     []byte
}

// PieceTable implements an O(log N) line-indexed piece table for large UTF-8 text buffers.
type PieceTable struct {
	original   []byte
	origLF     []int // sorted byte offsets of '\n' in original
	add        []byte
	pieces     []Piece
	totalBytes int
	totalLF    int
}

// NewPieceTable initializes a PieceTable from initial bytes.
func NewPieceTable(initial []byte) *PieceTable {
	orig := make([]byte, len(initial))
	copy(orig, initial)
	var origLF []int
	for i, b := range orig {
		if b == '\n' {
			origLF = append(origLF, i)
		}
	}
	pt := &PieceTable{
		original:   orig,
		origLF:     origLF,
		totalBytes: len(orig),
		totalLF:    len(origLF),
	}
	if len(orig) > 0 {
		pt.pieces = []Piece{{
			Source: SourceOriginal,
			Start:  0,
			Length: len(orig),
			LFCnt:  len(origLF),
		}}
	}
	return pt
}

func (pt *PieceTable) pieceSlice(p Piece) []byte {
	if p.Source == SourceOriginal {
		return pt.original[p.Start : p.Start+p.Length]
	}
	return pt.add[p.Start : p.Start+p.Length]
}

func (pt *PieceTable) countLF(src BufferSource, start, length int) int {
	if length <= 0 {
		return 0
	}
	if src == SourceOriginal {
		// Binary search pt.origLF for range [start, start+length).
		lo := lowerBoundInt(pt.origLF, start)
		hi := lowerBoundInt(pt.origLF, start+length)
		return hi - lo
	}
	cnt := 0
	s := pt.add[start : start+length]
	for _, b := range s {
		if b == '\n' {
			cnt++
		}
	}
	return cnt
}

func lowerBoundInt(a []int, target int) int {
	lo, hi := 0, len(a)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if a[mid] < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// TotalBytes returns the current document byte length.
func (pt *PieceTable) TotalBytes() int {
	return pt.totalBytes
}

// LineCount returns the number of lines in the document (always >= 1).
func (pt *PieceTable) LineCount() int {
	return 1 + pt.totalLF
}

// locate finds (pieceIdx, innerOffset) for bytePos in [0, totalBytes].
func (pt *PieceTable) locate(bytePos int) (int, int) {
	if bytePos <= 0 || len(pt.pieces) == 0 {
		return 0, 0
	}
	if bytePos >= pt.totalBytes {
		last := len(pt.pieces) - 1
		return last, pt.pieces[last].Length
	}
	acc := 0
	for i, p := range pt.pieces {
		if bytePos <= acc+p.Length {
			return i, bytePos - acc
		}
		acc += p.Length
	}
	last := len(pt.pieces) - 1
	return last, pt.pieces[last].Length
}

// Insert inserts data at bytePos and returns the UndoOp representing this edit.
func (pt *PieceTable) Insert(bytePos int, data []byte) UndoOp {
	if len(data) == 0 {
		return UndoOp{IsInsert: true, BytePos: bytePos}
	}
	if bytePos < 0 {
		bytePos = 0
	}
	if bytePos > pt.totalBytes {
		bytePos = pt.totalBytes
	}
	cp := make([]byte, len(data))
	copy(cp, data)

	addStart := len(pt.add)
	pt.add = append(pt.add, cp...)
	lf := bytes.Count(cp, []byte{'\n'})
	newPiece := Piece{
		Source: SourceAdd,
		Start:  addStart,
		Length: len(cp),
		LFCnt:  lf,
	}

	if len(pt.pieces) == 0 {
		pt.pieces = []Piece{newPiece}
		pt.totalBytes += len(cp)
		pt.totalLF += lf
		return UndoOp{IsInsert: true, BytePos: bytePos, Data: cp}
	}

	idx, off := pt.locate(bytePos)
	p := pt.pieces[idx]

	// Coalesce contiguous append at the end of an Add piece that ends at addStart.
	if off == p.Length && p.Source == SourceAdd && p.Start+p.Length == addStart {
		pt.pieces[idx].Length += len(cp)
		pt.pieces[idx].LFCnt += lf
		pt.totalBytes += len(cp)
		pt.totalLF += lf
		return UndoOp{IsInsert: true, BytePos: bytePos, Data: cp}
	}

	if off == 0 {
		// Insert before idx (check coalesce with idx-1).
		if idx > 0 {
			prev := pt.pieces[idx-1]
			if prev.Source == SourceAdd && prev.Start+prev.Length == addStart {
				pt.pieces[idx-1].Length += len(cp)
				pt.pieces[idx-1].LFCnt += lf
				pt.totalBytes += len(cp)
				pt.totalLF += lf
				return UndoOp{IsInsert: true, BytePos: bytePos, Data: cp}
			}
		}
		pt.splicePieces(idx, 0, newPiece)
	} else if off == p.Length {
		pt.splicePieces(idx+1, 0, newPiece)
	} else {
		left := Piece{
			Source: p.Source,
			Start:  p.Start,
			Length: off,
			LFCnt:  pt.countLF(p.Source, p.Start, off),
		}
		right := Piece{
			Source: p.Source,
			Start:  p.Start + off,
			Length: p.Length - off,
			LFCnt:  p.LFCnt - left.LFCnt,
		}
		pt.splicePieces(idx, 1, left, newPiece, right)
	}

	pt.totalBytes += len(cp)
	pt.totalLF += lf
	return UndoOp{IsInsert: true, BytePos: bytePos, Data: cp}
}

// Delete removes up to delLen bytes starting at bytePos and returns the UndoOp.
func (pt *PieceTable) Delete(bytePos int, delLen int) UndoOp {
	if delLen <= 0 || bytePos >= pt.totalBytes {
		return UndoOp{IsInsert: false, BytePos: bytePos}
	}
	if bytePos < 0 {
		delLen += bytePos
		bytePos = 0
	}
	if bytePos+delLen > pt.totalBytes {
		delLen = pt.totalBytes - bytePos
	}
	if delLen <= 0 {
		return UndoOp{IsInsert: false, BytePos: bytePos}
	}

	deleted := pt.Slice(bytePos, bytePos+delLen)
	delLF := bytes.Count(deleted, []byte{'\n'})

	endPos := bytePos + delLen
	var next []Piece
	acc := 0
	for _, p := range pt.pieces {
		pStart := acc
		pEnd := acc + p.Length
		acc = pEnd

		if pEnd <= bytePos || pStart >= endPos {
			next = append(next, p)
			continue
		}
		if pStart < bytePos {
			keep := bytePos - pStart
			next = append(next, Piece{
				Source: p.Source,
				Start:  p.Start,
				Length: keep,
				LFCnt:  pt.countLF(p.Source, p.Start, keep),
			})
		}
		if pEnd > endPos {
			skip := endPos - pStart
			keep := pEnd - endPos
			next = append(next, Piece{
				Source: p.Source,
				Start:  p.Start + skip,
				Length: keep,
				LFCnt:  pt.countLF(p.Source, p.Start+skip, keep),
			})
		}
	}
	pt.pieces = next
	pt.totalBytes -= delLen
	pt.totalLF -= delLF
	return UndoOp{IsInsert: false, BytePos: bytePos, Data: deleted}
}

// ApplyOp executes an UndoOp forward (reverse=false) or inverted (reverse=true).
func (pt *PieceTable) ApplyOp(op UndoOp, reverse bool) {
	if len(op.Data) == 0 {
		return
	}
	doInsert := op.IsInsert
	if reverse {
		doInsert = !doInsert
	}
	if doInsert {
		pt.Insert(op.BytePos, op.Data)
	} else {
		pt.Delete(op.BytePos, len(op.Data))
	}
}

func (pt *PieceTable) splicePieces(idx, delCount int, ins ...Piece) {
	tailCount := len(pt.pieces) - (idx + delCount)
	newLen := idx + len(ins) + tailCount
	out := make([]Piece, newLen)
	copy(out[:idx], pt.pieces[:idx])
	copy(out[idx:], ins)
	copy(out[idx+len(ins):], pt.pieces[idx+delCount:])
	pt.pieces = out
}

// Slice returns a copy of bytes in [start, end).
func (pt *PieceTable) Slice(start, end int) []byte {
	if start < 0 {
		start = 0
	}
	if end > pt.totalBytes {
		end = pt.totalBytes
	}
	if end <= start {
		return nil
	}
	out := make([]byte, 0, end-start)
	acc := 0
	for _, p := range pt.pieces {
		pStart := acc
		pEnd := acc + p.Length
		acc = pEnd
		if pEnd <= start {
			continue
		}
		if pStart >= end {
			break
		}
		lo := 0
		if start > pStart {
			lo = start - pStart
		}
		hi := p.Length
		if end < pEnd {
			hi = end - pStart
		}
		out = append(out, pt.pieceSlice(p)[lo:hi]...)
	}
	return out
}

// Bytes returns a full copy of the document bytes.
func (pt *PieceTable) Bytes() []byte {
	out := make([]byte, 0, pt.totalBytes)
	for _, p := range pt.pieces {
		out = append(out, pt.pieceSlice(p)...)
	}
	return out
}

// WriteTo streams the document directly to w without allocating a full copy.
func (pt *PieceTable) WriteTo(w io.Writer) (int64, error) {
	var total int64
	for _, p := range pt.pieces {
		b := pt.pieceSlice(p)
		for len(b) > 0 {
			n, err := w.Write(b)
			total += int64(n)
			if err != nil {
				return total, err
			}
			b = b[n:]
		}
	}
	return total, nil
}

// LineStartByte returns the 0-based byte offset where 0-based lineIdx starts.
func (pt *PieceTable) LineStartByte(lineIdx int) int {
	if lineIdx <= 0 {
		return 0
	}
	if lineIdx >= pt.LineCount() {
		return pt.totalBytes
	}
	targetLF := lineIdx // lineIdx starts right after the lineIdx-th '\n' (1-based)
	lfSeen := 0
	byteAcc := 0
	for _, p := range pt.pieces {
		if lfSeen+p.LFCnt < targetLF {
			lfSeen += p.LFCnt
			byteAcc += p.Length
			continue
		}
		// The target '\n' lies inside this piece.
		k := targetLF - lfSeen // 1-based '\n' inside this piece
		if p.Source == SourceOriginal {
			baseIdx := lowerBoundInt(pt.origLF, p.Start)
			lfOffset := pt.origLF[baseIdx+k-1]
			return byteAcc + (lfOffset - p.Start) + 1
		}
		s := pt.add[p.Start : p.Start+p.Length]
		cnt := 0
		for i, b := range s {
			if b == '\n' {
				cnt++
				if cnt == k {
					return byteAcc + i + 1
				}
			}
		}
	}
	return pt.totalBytes
}

// LineBounds returns [startByte, endByte) of 0-based lineIdx excluding the trailing '\n' (and '\r' if CRLF).
func (pt *PieceTable) LineBounds(lineIdx int) (int, int) {
	if lineIdx < 0 {
		lineIdx = 0
	}
	if lineIdx >= pt.LineCount() {
		return pt.totalBytes, pt.totalBytes
	}
	start := pt.LineStartByte(lineIdx)
	var end int
	if lineIdx+1 < pt.LineCount() {
		nextStart := pt.LineStartByte(lineIdx + 1)
		end = nextStart - 1 // exclude '\n'
	} else {
		end = pt.totalBytes
	}
	if end < start {
		end = start
	}
	return start, end
}

// LineBytes returns a copy of the content of 0-based lineIdx (without trailing '\n').
func (pt *PieceTable) LineBytes(lineIdx int) []byte {
	start, end := pt.LineBounds(lineIdx)
	if end <= start {
		return nil
	}
	b := pt.Slice(start, end)
	if len(b) > 0 && b[len(b)-1] == '\r' {
		b = b[:len(b)-1]
	}
	return b
}

// Search finds the next match of re starting from (startLine, startByteInLine), wrapping around once.
func (pt *PieceTable) Search(re *regexx.Regex, startLine, startByteInLine int) (found bool, lineIdx, byteInLine, matchLen int) {
	if re == nil {
		return false, 0, 0, 0
	}
	nLines := pt.LineCount()
	if nLines == 0 {
		return false, 0, 0, 0
	}
	if startLine < 0 || startLine >= nLines {
		startLine = 0
		startByteInLine = 0
	}

	// First pass: startLine from startByteInLine .. nLines-1
	for i := startLine; i < nLines; i++ {
		line := pt.LineBytes(i)
		off := 0
		if i == startLine && startByteInLine > 0 {
			if startByteInLine >= len(line) {
				continue
			}
			off = startByteInLine
		}
		if m, ok := re.FindFirst(line[off:]); ok {
			return true, i, off + m.Start, m.End - m.Start
		}
	}
	// Wrap around: 0 .. startLine
	for i := 0; i <= startLine; i++ {
		line := pt.LineBytes(i)
		if m, ok := re.FindFirst(line); ok {
			return true, i, m.Start, m.End - m.Start
		}
	}
	return false, 0, 0, 0
}

func formatUint(v int) string {
	return coreio.FormatUintDecimal(uint64(v))
}

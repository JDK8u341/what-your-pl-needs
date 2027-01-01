package colx

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

func init() {
	_ = cborx.MaxNestingDepth
}

const (
	FileMagic = "WYPNCOL1"
	FooterTag = "COL1FOOT"
)

// ColType enumerates supported column storage types.
type ColType uint8

const (
	TypeTimestamp ColType = 1
	TypeInt64     ColType = 2
	TypeFloat64   ColType = 3
	TypeString    ColType = 4
)

// ParseColType converts a schema type string into ColType.
func ParseColType(s string) (ColType, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "timestamp", "timestamp_ns":
		return TypeTimestamp, nil
	case "int64":
		return TypeInt64, nil
	case "float64":
		return TypeFloat64, nil
	case "string":
		return TypeString, nil
	default:
		return 0, errors.New("colx: unsupported column type: " + s)
	}
}

func (t ColType) String() string {
	switch t {
	case TypeTimestamp:
		return "timestamp"
	case TypeInt64:
		return "int64"
	case TypeFloat64:
		return "float64"
	case TypeString:
		return "string"
	default:
		return "unknown"
	}
}

// ColumnSchema defines one column's name and type.
type ColumnSchema struct {
	Name string
	Type ColType
}

// Schema is an ordered list of columns.
type Schema []ColumnSchema

// ParseSchemaJSON parses a JSON array of {"name":..., "type":...} objects.
func ParseSchemaJSON(data []byte) (Schema, error) {
	v, err := jsonx.Parse(data, 32)
	if err != nil || v.Kind != jsonx.KindArray || len(v.Arr) == 0 {
		return nil, errors.New("colx: schema must be a non-empty JSON array")
	}
	seen := mapx.NewStringMap[bool]()
	s := make(Schema, 0, len(v.Arr))
	for _, item := range v.Arr {
		if item.Kind != jsonx.KindObject {
			return nil, errors.New("colx: schema element must be object")
		}
		nv, ok1 := item.ObjGet("name")
		tv, ok2 := item.ObjGet("type")
		if !ok1 || nv.Kind != jsonx.KindString || nv.Str == "" || !ok2 || tv.Kind != jsonx.KindString {
			return nil, errors.New("colx: schema element requires string 'name' and 'type'")
		}
		if seen.Has(nv.Str) {
			return nil, errors.New("colx: duplicate column name: " + nv.Str)
		}
		seen.Put(nv.Str, true)
		ct, err := ParseColType(tv.Str)
		if err != nil {
			return nil, err
		}
		s = append(s, ColumnSchema{Name: nv.Str, Type: ct})
	}
	return s, nil
}

// ZoneMap stores per-column-chunk min/max statistics for row-group pruning.
type ZoneMap struct {
	HasNonNull bool
	NullCount  uint32
	RowCount   uint32
	MinI64     int64
	MaxI64     int64
	MinF64     float64
	MaxF64     float64
	MinStr     string
	MaxStr     string
}

type chunkMeta struct {
	Offset uint64
	Length uint32
	CRC32  uint32
	Zone   ZoneMap
}

// RowGroup describes one row group in the footer.
type RowGroup struct {
	RowCount uint32
	Chunks   []chunkMeta
}

// ---------- Bit-Exact Codecs ----------

func writeBits64(mw *bitpackx.MSBWriter, val uint64, n uint) error {
	if n == 0 {
		return nil
	}
	if n <= 32 {
		return mw.WriteBits(uint32(val), n)
	}
	hiBits := n - 32
	if err := mw.WriteBits(uint32(val>>32), hiBits); err != nil {
		return err
	}
	return mw.WriteBits(uint32(val), 32)
}

func readBits64(mr *bitpackx.MSBReader, n uint) (uint64, error) {
	if n == 0 {
		return 0, nil
	}
	if n <= 32 {
		v, err := mr.ReadBits(n)
		return uint64(v), err
	}
	hiBits := n - 32
	hi, err := mr.ReadBits(hiBits)
	if err != nil {
		return 0, err
	}
	lo, err := mr.ReadBits(32)
	if err != nil {
		return 0, err
	}
	return (uint64(hi) << 32) | uint64(lo), nil
}

// GorillaEncode compresses float64 values bit-for-bit using Facebook Gorilla XOR encoding.
func GorillaEncode(vals []float64) []byte {
	if len(vals) == 0 {
		return nil
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	mw := bitpackx.NewMSBWriter(bw)

	prevBits := math.Float64bits(vals[0])
	_ = writeBits64(mw, prevBits, 64)
	prevLead := uint8(0xFF)
	prevTrail := uint8(0)

	for i := 1; i < len(vals); i++ {
		curBits := math.Float64bits(vals[i])
		xor := prevBits ^ curBits
		if xor == 0 {
			_ = mw.WriteBits(0, 1)
		} else {
			_ = mw.WriteBits(1, 1)
			lz := bits.LeadingZeros64(xor)
			if lz > 31 {
				lz = 31
			}
			lead := uint8(lz)
			trail := uint8(bits.TrailingZeros64(xor))
			meaningful := uint8(64) - lead - trail
			if prevLead != 0xFF && lead >= prevLead && trail >= prevTrail {
				_ = mw.WriteBits(0, 1)
				winLen := uint(64 - prevLead - prevTrail)
				_ = writeBits64(mw, xor>>prevTrail, winLen)
			} else {
				_ = mw.WriteBits(1, 1)
				_ = mw.WriteBits(uint32(lead), 5)
				_ = mw.WriteBits(uint32(meaningful-1), 6)
				_ = writeBits64(mw, xor>>trail, uint(meaningful))
				prevLead = lead
				prevTrail = trail
			}
		}
		prevBits = curBits
	}
	_ = mw.Flush()
	return buf.Bytes()
}

// GorillaDecode decodes exactly count float64 values bit-for-bit from Gorilla XOR bytes.
func GorillaDecode(data []byte, count int) ([]float64, error) {
	if count == 0 {
		return nil, nil
	}
	br := coreio.NewBufReader(bytes.NewReader(data))
	mr := bitpackx.NewMSBReader(br)

	out := make([]float64, count)
	prevBits, err := readBits64(mr, 64)
	if err != nil {
		return nil, err
	}
	out[0] = math.Float64frombits(prevBits)
	prevLead := uint8(0xFF)
	prevTrail := uint8(0)

	for i := 1; i < count; i++ {
		b0, err := mr.ReadBit()
		if err != nil {
			return nil, err
		}
		if b0 == 0 {
			out[i] = math.Float64frombits(prevBits)
			continue
		}
		b1, err := mr.ReadBit()
		if err != nil {
			return nil, err
		}
		var xor uint64
		if b1 == 0 {
			if prevLead == 0xFF {
				return nil, errors.New("colx: gorilla window reuse before initialization")
			}
			winLen := uint(64 - prevLead - prevTrail)
			v, err := readBits64(mr, winLen)
			if err != nil {
				return nil, err
			}
			xor = v << prevTrail
		} else {
			lBits, err := mr.ReadBits(5)
			if err != nil {
				return nil, err
			}
			mBits, err := mr.ReadBits(6)
			if err != nil {
				return nil, err
			}
			lead := uint8(lBits)
			meaningful := uint8(mBits + 1)
			if lead+meaningful > 64 {
				return nil, errors.New("colx: invalid gorilla window")
			}
			trail := uint8(64) - lead - meaningful
			v, err := readBits64(mr, uint(meaningful))
			if err != nil {
				return nil, err
			}
			xor = v << trail
			prevLead = lead
			prevTrail = trail
		}
		curBits := prevBits ^ xor
		out[i] = math.Float64frombits(curBits)
		prevBits = curBits
	}
	return out, nil
}

// DeltaOfDeltaEncode encodes timestamp int64 values using Gorilla Delta-of-Delta bit buckets.
func DeltaOfDeltaEncode(vals []int64) []byte {
	if len(vals) == 0 {
		return nil
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	mw := bitpackx.NewMSBWriter(bw)

	_ = writeBits64(mw, uint64(vals[0]), 64)
	if len(vals) == 1 {
		_ = mw.Flush()
		return buf.Bytes()
	}
	prevDelta := vals[1] - vals[0]
	_ = writeBits64(mw, uint64(prevDelta), 64)

	for i := 2; i < len(vals); i++ {
		delta := vals[i] - vals[i-1]
		dod := delta - prevDelta
		switch {
		case dod == 0:
			_ = mw.WriteBits(0, 1)
		case dod >= -63 && dod <= 64:
			_ = mw.WriteBits(0b10, 2)
			_ = mw.WriteBits(uint32(dod+63), 7)
		case dod >= -255 && dod <= 256:
			_ = mw.WriteBits(0b110, 3)
			_ = mw.WriteBits(uint32(dod+255), 9)
		case dod >= -2047 && dod <= 2048:
			_ = mw.WriteBits(0b1110, 4)
			_ = mw.WriteBits(uint32(dod+2047), 12)
		default:
			_ = mw.WriteBits(0b1111, 4)
			_ = writeBits64(mw, uint64(dod), 64)
		}
		prevDelta = delta
	}
	_ = mw.Flush()
	return buf.Bytes()
}

// DeltaOfDeltaDecode decodes count int64 timestamps encoded by DeltaOfDeltaEncode.
func DeltaOfDeltaDecode(data []byte, count int) ([]int64, error) {
	if count == 0 {
		return nil, nil
	}
	br := coreio.NewBufReader(bytes.NewReader(data))
	mr := bitpackx.NewMSBReader(br)

	out := make([]int64, count)
	t0, err := readBits64(mr, 64)
	if err != nil {
		return nil, err
	}
	out[0] = int64(t0)
	if count == 1 {
		return out, nil
	}
	d1, err := readBits64(mr, 64)
	if err != nil {
		return nil, err
	}
	prevDelta := int64(d1)
	out[1] = out[0] + prevDelta

	for i := 2; i < count; i++ {
		b0, err := mr.ReadBit()
		if err != nil {
			return nil, err
		}
		var dod int64
		if b0 == 0 {
			dod = 0
		} else {
			b1, err := mr.ReadBit()
			if err != nil {
				return nil, err
			}
			if b1 == 0 {
				v, err := mr.ReadBits(7)
				if err != nil {
					return nil, err
				}
				dod = int64(v) - 63
			} else {
				b2, err := mr.ReadBit()
				if err != nil {
					return nil, err
				}
				if b2 == 0 {
					v, err := mr.ReadBits(9)
					if err != nil {
						return nil, err
					}
					dod = int64(v) - 255
				} else {
					b3, err := mr.ReadBit()
					if err != nil {
						return nil, err
					}
					if b3 == 0 {
						v, err := mr.ReadBits(12)
						if err != nil {
							return nil, err
						}
						dod = int64(v) - 2047
					} else {
						v, err := readBits64(mr, 64)
						if err != nil {
							return nil, err
						}
						dod = int64(v)
					}
				}
			}
		}
		delta := prevDelta + dod
		out[i] = out[i-1] + delta
		prevDelta = delta
	}
	return out, nil
}

func encodeInt64Stream(vals []int64) []byte {
	if len(vals) == 0 {
		return nil
	}
	// Encode both RLE and Delta+ZigZag and pick the smaller encoding!
	var rle []byte
	rle = append(rle, 1) // mode 1 = RLE
	var i int
	for i < len(vals) {
		j := i + 1
		for j < len(vals) && vals[j] == vals[i] {
			j++
		}
		rle = bitpackx.EncodeULEB128(rle, uint64(j-i))
		rle = bitpackx.EncodeULEB128(rle, bitpackx.ZigZag64Encode(vals[i]))
		i = j
	}

	var delta []byte
	delta = append(delta, 0) // mode 0 = Delta+ZigZag
	var prev int64
	for _, v := range vals {
		delta = bitpackx.EncodeULEB128(delta, bitpackx.ZigZag64Encode(v-prev))
		prev = v
	}
	if len(rle) < len(delta) {
		return rle
	}
	return delta
}

func decodeInt64Stream(data []byte, count int) ([]int64, error) {
	if count == 0 {
		return nil, nil
	}
	if len(data) == 0 {
		return nil, errors.New("colx: empty int64 payload")
	}
	mode := data[0]
	pos := 1
	out := make([]int64, 0, count)
	if mode == 1 {
		for len(out) < count {
			runLen, p1, err := bitpackx.DecodeULEB64(data, pos)
			if err != nil {
				return nil, err
			}
			zz, p2, err := bitpackx.DecodeULEB64(data, p1)
			if err != nil {
				return nil, err
			}
			pos = p2
			val := bitpackx.ZigZag64Decode(zz)
			for k := uint64(0); k < runLen; k++ {
				out = append(out, val)
			}
		}
		if len(out) != count {
			return nil, errors.New("colx: int64 RLE count mismatch")
		}
		return out, nil
	}
	var prev int64
	for i := 0; i < count; i++ {
		zz, p1, err := bitpackx.DecodeULEB64(data, pos)
		if err != nil {
			return nil, err
		}
		pos = p1
		prev += bitpackx.ZigZag64Decode(zz)
		out = append(out, prev)
	}
	return out, nil
}

func encodeStringStream(vals []string) []byte {
	if len(vals) == 0 {
		return nil
	}
	dictMap := mapx.NewStringMap[uint32]()
	var dict []string
	ids := make([]uint32, len(vals))
	for i, s := range vals {
		if id, ok := dictMap.Get(s); ok {
			ids[i] = id
		} else {
			id = uint32(len(dict))
			dictMap.Put(s, id)
			dict = append(dict, s)
			ids[i] = id
		}
	}

	var out []byte
	out = bitpackx.EncodeULEB128(out, uint64(len(dict)))
	for _, s := range dict {
		out = bitpackx.EncodeULEB128(out, uint64(len(s)))
		out = append(out, s...)
	}

	// Compare RLE vs bit-packed IDs
	var rle []byte
	rle = append(rle, 1)
	for i := 0; i < len(ids); {
		j := i + 1
		for j < len(ids) && ids[j] == ids[i] {
			j++
		}
		rle = bitpackx.EncodeULEB128(rle, uint64(j-i))
		rle = bitpackx.EncodeULEB128(rle, uint64(ids[i]))
		i = j
	}

	bitWidth := uint(0)
	if len(dict) > 1 {
		bitWidth = uint(bits.Len32(uint32(len(dict) - 1)))
	}
	var bp bytes.Buffer
	bp.WriteByte(0)
	if bitWidth > 0 {
		bw := coreio.NewBufWriter(&bp)
		mw := bitpackx.NewMSBWriter(bw)
		for _, id := range ids {
			_ = mw.WriteBits(id, bitWidth)
		}
		_ = mw.Flush()
	}
	if len(rle) < bp.Len() {
		return append(out, rle...)
	}
	return append(out, bp.Bytes()...)
}

func decodeStringStream(data []byte, count int) ([]string, error) {
	if count == 0 {
		return nil, nil
	}
	pos := 0
	dictLen, pos, err := bitpackx.DecodeULEB64(data, pos)
	if err != nil {
		return nil, err
	}
	dict := make([]string, dictLen)
	for i := uint64(0); i < dictLen; i++ {
		slen, p1, err := bitpackx.DecodeULEB64(data, pos)
		if err != nil || p1+int(slen) > len(data) {
			return nil, errors.New("colx: corrupt string dictionary")
		}
		dict[i] = string(data[p1 : p1+int(slen)])
		pos = p1 + int(slen)
	}
	if pos >= len(data) {
		return nil, errors.New("colx: missing string ID stream")
	}
	mode := data[pos]
	pos++
	out := make([]string, 0, count)
	if mode == 1 {
		for len(out) < count {
			runLen, p1, err := bitpackx.DecodeULEB64(data, pos)
			if err != nil {
				return nil, err
			}
			id, p2, err := bitpackx.DecodeULEB64(data, p1)
			if err != nil || int(id) >= len(dict) {
				return nil, errors.New("colx: invalid dict id in RLE")
			}
			pos = p2
			s := dict[id]
			for k := uint64(0); k < runLen; k++ {
				out = append(out, s)
			}
		}
		if len(out) != count {
			return nil, errors.New("colx: string RLE count mismatch")
		}
		return out, nil
	}
	bitWidth := uint(0)
	if len(dict) > 1 {
		bitWidth = uint(bits.Len32(uint32(len(dict) - 1)))
	}
	if bitWidth == 0 {
		for i := 0; i < count; i++ {
			out = append(out, dict[0])
		}
		return out, nil
	}
	br := coreio.NewBufReader(bytes.NewReader(data[pos:]))
	mr := bitpackx.NewMSBReader(br)
	for i := 0; i < count; i++ {
		id, err := mr.ReadBits(bitWidth)
		if err != nil || int(id) >= len(dict) {
			return nil, errors.New("colx: invalid bitpacked dict id")
		}
		out = append(out, dict[id])
	}
	return out, nil
}

// ---------- Columnar Writer ----------

// ColumnValues stores typed values + null bitmap for one column inside a row group.
type ColumnValues struct {
	Type    ColType
	IsNull  []bool
	I64Vals []int64
	F64Vals []float64
	StrVals []string
}

// Writer writes Row Groups sequentially to a columnar file and appends a CRC-checked Footer.
type Writer struct {
	schema    Schema
	rgRows    int
	file      *os.File
	offset    uint64
	rowGroups []RowGroup
	totalRows uint64
	colBytes  []uint64

	curRows int
	bufCols []ColumnValues
	closed  bool
}

// NewWriter creates a columnar file at outPath with given schema and rowGroupRows.
func NewWriter(outPath string, schema Schema, rowGroupRows int) (*Writer, error) {
	if rowGroupRows <= 0 {
		rowGroupRows = 8192
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	var hdr [12]byte
	copy(hdr[0:8], FileMagic)
	writeLE32(hdr[8:12], uint32(len(schema)))
	if err := writeAll(f, hdr[:]); err != nil {
		_ = f.Close()
		return nil, err
	}
	w := &Writer{
		schema:   schema,
		rgRows:   rowGroupRows,
		file:     f,
		offset:   12,
		colBytes: make([]uint64, len(schema)),
		bufCols:  make([]ColumnValues, len(schema)),
	}
	for i, c := range schema {
		w.bufCols[i].Type = c.Type
	}
	return w, nil
}

func writeLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func readLE32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func writeLE64(b []byte, v uint64) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	b[4] = byte(v >> 32)
	b[5] = byte(v >> 40)
	b[6] = byte(v >> 48)
	b[7] = byte(v >> 56)
}

func readLE64(b []byte) uint64 {
	return uint64(b[0]) | (uint64(b[1]) << 8) | (uint64(b[2]) << 16) | (uint64(b[3]) << 24) |
		(uint64(b[4]) << 32) | (uint64(b[5]) << 40) | (uint64(b[6]) << 48) | (uint64(b[7]) << 56)
}

func writeAll(f *os.File, b []byte) error {
	for len(b) > 0 {
		n, err := f.Write(b)
		if n > 0 {
			b = b[n:]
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

// Cell represents one raw typed input cell.
type Cell struct {
	IsNull bool
	I64    int64
	F64    float64
	Str    string
}

// AddRow appends one row (matching Schema column count/types), flushing a RowGroup when full.
func (w *Writer) AddRow(row []Cell) error {
	if len(row) != len(w.schema) {
		return errors.New("colx: row column count mismatch")
	}
	for i, c := range row {
		bc := &w.bufCols[i]
		bc.IsNull = append(bc.IsNull, c.IsNull)
		if !c.IsNull {
			switch bc.Type {
			case TypeTimestamp, TypeInt64:
				bc.I64Vals = append(bc.I64Vals, c.I64)
			case TypeFloat64:
				bc.F64Vals = append(bc.F64Vals, c.F64)
			case TypeString:
				bc.StrVals = append(bc.StrVals, c.Str)
			}
		}
	}
	w.curRows++
	w.totalRows++
	if w.curRows >= w.rgRows {
		return w.flushRowGroup()
	}
	return nil
}

func (w *Writer) flushRowGroup() error {
	if w.curRows == 0 {
		return nil
	}
	rg := RowGroup{
		RowCount: uint32(w.curRows),
		Chunks:   make([]chunkMeta, len(w.schema)),
	}
	bmBytes := (w.curRows + 7) / 8
	for ci, cs := range w.schema {
		bc := &w.bufCols[ci]
		zm := ZoneMap{RowCount: uint32(w.curRows)}
		bm := make([]byte, bmBytes)
		for r, isN := range bc.IsNull {
			if isN {
				bm[r>>3] |= 1 << (r & 7)
				zm.NullCount++
			}
		}

		var payload []byte
		switch cs.Type {
		case TypeTimestamp:
			if len(bc.I64Vals) > 0 {
				zm.HasNonNull = true
				zm.MinI64, zm.MaxI64 = bc.I64Vals[0], bc.I64Vals[0]
				for _, v := range bc.I64Vals[1:] {
					if v < zm.MinI64 {
						zm.MinI64 = v
					}
					if v > zm.MaxI64 {
						zm.MaxI64 = v
					}
				}
				payload = DeltaOfDeltaEncode(bc.I64Vals)
			}
		case TypeInt64:
			if len(bc.I64Vals) > 0 {
				zm.HasNonNull = true
				zm.MinI64, zm.MaxI64 = bc.I64Vals[0], bc.I64Vals[0]
				for _, v := range bc.I64Vals[1:] {
					if v < zm.MinI64 {
						zm.MinI64 = v
					}
					if v > zm.MaxI64 {
						zm.MaxI64 = v
					}
				}
				payload = encodeInt64Stream(bc.I64Vals)
			}
		case TypeFloat64:
			if len(bc.F64Vals) > 0 {
				zm.HasNonNull = true
				zm.MinF64, zm.MaxF64 = bc.F64Vals[0], bc.F64Vals[0]
				for _, v := range bc.F64Vals[1:] {
					if math.IsNaN(zm.MinF64) || v < zm.MinF64 {
						zm.MinF64 = v
					}
					if math.IsNaN(zm.MaxF64) || v > zm.MaxF64 {
						zm.MaxF64 = v
					}
				}
				payload = GorillaEncode(bc.F64Vals)
			}
		case TypeString:
			if len(bc.StrVals) > 0 {
				zm.HasNonNull = true
				zm.MinStr, zm.MaxStr = bc.StrVals[0], bc.StrVals[0]
				for _, v := range bc.StrVals[1:] {
					if v < zm.MinStr {
						zm.MinStr = v
					}
					if v > zm.MaxStr {
						zm.MaxStr = v
					}
				}
				payload = encodeStringStream(bc.StrVals)
			}
		}

		// Chunk frame: [hasNullBitmap:u8 | bitmap_if_any | payload]
		hasNulls := zm.NullCount > 0
		var chunk []byte
		if hasNulls {
			chunk = make([]byte, 1+len(bm)+len(payload))
			chunk[0] = 1
			copy(chunk[1:], bm)
			copy(chunk[1+len(bm):], payload)
		} else {
			chunk = make([]byte, 1+len(payload))
			chunk[0] = 0
			copy(chunk[1:], payload)
		}
		crc := crcx.SumCRC32(chunk)
		if err := writeAll(w.file, chunk); err != nil {
			return err
		}
		rg.Chunks[ci] = chunkMeta{
			Offset: w.offset,
			Length: uint32(len(chunk)),
			CRC32:  crc,
			Zone:   zm,
		}
		w.offset += uint64(len(chunk))
		w.colBytes[ci] += uint64(len(chunk))

		bc.IsNull = bc.IsNull[:0]
		bc.I64Vals = bc.I64Vals[:0]
		bc.F64Vals = bc.F64Vals[:0]
		bc.StrVals = bc.StrVals[:0]
	}
	w.rowGroups = append(w.rowGroups, rg)
	w.curRows = 0
	return nil
}

// Close flushes remaining rows, writes footer + CRC, syncs, and closes the file.
func (w *Writer) Close() error {
	if w.closed {
		return nil
	}
	if err := w.flushRowGroup(); err != nil {
		_ = w.file.Close()
		w.closed = true
		return err
	}

	var foot []byte
	foot = bitpackx.EncodeULEB128(foot, uint64(len(w.schema)))
	for _, cs := range w.schema {
		foot = bitpackx.EncodeULEB128(foot, uint64(len(cs.Name)))
		foot = append(foot, cs.Name...)
		foot = append(foot, byte(cs.Type))
	}
	foot = bitpackx.EncodeULEB128(foot, w.totalRows)
	foot = bitpackx.EncodeULEB128(foot, uint64(len(w.rowGroups)))
	for _, rg := range w.rowGroups {
		foot = bitpackx.EncodeULEB128(foot, uint64(rg.RowCount))
		for ci, cm := range rg.Chunks {
			foot = bitpackx.EncodeULEB128(foot, cm.Offset)
			foot = bitpackx.EncodeULEB128(foot, uint64(cm.Length))
			var crcB [4]byte
			writeLE32(crcB[:], cm.CRC32)
			foot = append(foot, crcB[:]...)
			zm := cm.Zone
			if zm.HasNonNull {
				foot = append(foot, 1)
			} else {
				foot = append(foot, 0)
			}
			foot = bitpackx.EncodeULEB128(foot, uint64(zm.NullCount))
			if zm.HasNonNull {
				switch w.schema[ci].Type {
				case TypeTimestamp, TypeInt64:
					var b16 [16]byte
					writeLE64(b16[0:8], uint64(zm.MinI64))
					writeLE64(b16[8:16], uint64(zm.MaxI64))
					foot = append(foot, b16[:]...)
				case TypeFloat64:
					var b16 [16]byte
					writeLE64(b16[0:8], math.Float64bits(zm.MinF64))
					writeLE64(b16[8:16], math.Float64bits(zm.MaxF64))
					foot = append(foot, b16[:]...)
				case TypeString:
					foot = bitpackx.EncodeULEB128(foot, uint64(len(zm.MinStr)))
					foot = append(foot, zm.MinStr...)
					foot = bitpackx.EncodeULEB128(foot, uint64(len(zm.MaxStr)))
					foot = append(foot, zm.MaxStr...)
				}
			}
		}
	}

	footOff := w.offset
	footCRC := crcx.SumCRC32(foot)
	if err := writeAll(w.file, foot); err != nil {
		_ = w.file.Close()
		w.closed = true
		return err
	}
	var tail [20]byte
	writeLE64(tail[0:8], footOff)
	writeLE32(tail[8:12], footCRC)
	copy(tail[12:20], FooterTag)
	if err := writeAll(w.file, tail[:]); err != nil {
		_ = w.file.Close()
		w.closed = true
		return err
	}
	if err := w.file.Sync(); err != nil {
		_ = w.file.Close()
		w.closed = true
		return err
	}
	w.closed = true
	return w.file.Close()
}

// IngestCSV streams CSV rows according to schema into a columnar file at outPath.
func IngestCSV(csvReader io.Reader, schema Schema, outPath string, rowGroupRows int) error {
	r := csvx.NewReader(coreio.NewBufReader(csvReader), ',')
	header, eof, err := r.NextRecord()
	if err != nil {
		return err
	}
	if eof {
		return errors.New("colx: empty CSV input")
	}
	colIdx := mapx.NewStringMap[int]()
	for i, h := range header {
		colIdx.Put(strings.TrimSpace(h), i)
	}
	srcIdx := make([]int, len(schema))
	for i, cs := range schema {
		idx, ok := colIdx.Get(cs.Name)
		if !ok {
			return errors.New("colx: CSV missing schema column: " + cs.Name)
		}
		srcIdx[i] = idx
	}

	w, err := NewWriter(outPath, schema, rowGroupRows)
	if err != nil {
		return err
	}
	rowBuf := make([]Cell, len(schema))
	for {
		rec, eof, err := r.NextRecord()
		if err != nil {
			_ = w.Close()
			return err
		}
		if eof {
			break
		}
		for i, cs := range schema {
			si := srcIdx[i]
			var raw string
			if si < len(rec) {
				raw = rec[si]
			}
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.EqualFold(trimmed, "null") {
				rowBuf[i] = Cell{IsNull: true}
				continue
			}
			switch cs.Type {
			case TypeTimestamp, TypeInt64:
				v, ok := coreio.ParseInt64(trimmed)
				if !ok {
					_ = w.Close()
					return errors.New("colx: invalid integer/timestamp: " + trimmed)
				}
				rowBuf[i] = Cell{I64: v}
			case TypeFloat64:
				v, ferr := strconv.ParseFloat(trimmed, 64)
				if ferr != nil {
					_ = w.Close()
					return errors.New("colx: invalid float64: " + trimmed)
				}
				rowBuf[i] = Cell{F64: v}
			case TypeString:
				rowBuf[i] = Cell{Str: raw}
			}
		}
		if err := w.AddRow(rowBuf); err != nil {
			_ = w.Close()
			return err
		}
	}
	return w.Close()
}

// ---------- Columnar Reader & Query Engine ----------

// FileStats summarizes a columnar file's metadata and per-column byte footprints.
type FileStats struct {
	RowGroups int
	TotalRows uint64
	FileBytes int64
	ColBytes  []uint64
}

// Reader reads a columnar file, verifying chunk CRCs and pruning Row Groups via Zone-Maps.
type Reader struct {
	file      *os.File
	fileBytes int64
	Schema    Schema
	TotalRows uint64
	RowGroups []RowGroup
	colIndex  *mapx.Map[string, int]
}

// OpenReader opens and validates the header & footer of a columnar file.
func OpenReader(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.Size() < 32 {
		_ = f.Close()
		return nil, errors.New("colx: invalid or truncated file")
	}
	var hdr [12]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil || string(hdr[0:8]) != FileMagic {
		_ = f.Close()
		return nil, errors.New("colx: bad file magic")
	}
	var tail [20]byte
	if _, err := f.ReadAt(tail[:], st.Size()-20); err != nil || string(tail[12:20]) != FooterTag {
		_ = f.Close()
		return nil, errors.New("colx: bad footer tag")
	}
	footOff := readLE64(tail[0:8])
	footCRC := readLE32(tail[8:12])
	footLen := st.Size() - 20 - int64(footOff)
	if footOff < 12 || footLen <= 0 {
		_ = f.Close()
		return nil, errors.New("colx: corrupt footer offset")
	}
	foot := make([]byte, footLen)
	if _, err := f.ReadAt(foot, int64(footOff)); err != nil {
		_ = f.Close()
		return nil, err
	}
	if crcx.SumCRC32(foot) != footCRC {
		_ = f.Close()
		return nil, errors.New("colx: footer CRC mismatch")
	}

	pos := 0
	nCols, pos, err := bitpackx.DecodeULEB64(foot, pos)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	schema := make(Schema, nCols)
	colIdx := mapx.NewStringMap[int]()
	for i := 0; i < int(nCols); i++ {
		nlen, p1, err := bitpackx.DecodeULEB64(foot, pos)
		if err != nil || p1+int(nlen)+1 > len(foot) {
			_ = f.Close()
			return nil, errors.New("colx: corrupt footer schema")
		}
		name := string(foot[p1 : p1+int(nlen)])
		ct := ColType(foot[p1+int(nlen)])
		pos = p1 + int(nlen) + 1
		schema[i] = ColumnSchema{Name: name, Type: ct}
		colIdx.Put(name, i)
	}
	totalRows, pos, err := bitpackx.DecodeULEB64(foot, pos)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	nRGs, pos, err := bitpackx.DecodeULEB64(foot, pos)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	rgs := make([]RowGroup, nRGs)
	for r := 0; r < int(nRGs); r++ {
		rc, p1, err := bitpackx.DecodeULEB64(foot, pos)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		pos = p1
		chunks := make([]chunkMeta, nCols)
		for ci := 0; ci < int(nCols); ci++ {
			off, p2, err := bitpackx.DecodeULEB64(foot, pos)
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			clen, p3, err := bitpackx.DecodeULEB64(foot, p2)
			if err != nil || p3+5 > len(foot) {
				_ = f.Close()
				return nil, errors.New("colx: corrupt footer chunk")
			}
			crc := readLE32(foot[p3 : p3+4])
			hasNonNull := foot[p3+4] != 0
			nullCnt, p4, err := bitpackx.DecodeULEB64(foot, p3+5)
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			pos = p4
			zm := ZoneMap{HasNonNull: hasNonNull, NullCount: uint32(nullCnt), RowCount: uint32(rc)}
			if hasNonNull {
				switch schema[ci].Type {
				case TypeTimestamp, TypeInt64:
					if pos+16 > len(foot) {
						_ = f.Close()
						return nil, errors.New("colx: truncated zone i64")
					}
					zm.MinI64 = int64(readLE64(foot[pos : pos+8]))
					zm.MaxI64 = int64(readLE64(foot[pos+8 : pos+16]))
					pos += 16
				case TypeFloat64:
					if pos+16 > len(foot) {
						_ = f.Close()
						return nil, errors.New("colx: truncated zone f64")
					}
					zm.MinF64 = math.Float64frombits(readLE64(foot[pos : pos+8]))
					zm.MaxF64 = math.Float64frombits(readLE64(foot[pos+8 : pos+16]))
					pos += 16
				case TypeString:
					l1, p5, err := bitpackx.DecodeULEB64(foot, pos)
					if err != nil || p5+int(l1) > len(foot) {
						_ = f.Close()
						return nil, errors.New("colx: truncated zone str")
					}
					zm.MinStr = string(foot[p5 : p5+int(l1)])
					pos = p5 + int(l1)
					l2, p6, err := bitpackx.DecodeULEB64(foot, pos)
					if err != nil || p6+int(l2) > len(foot) {
						_ = f.Close()
						return nil, errors.New("colx: truncated zone str2")
					}
					zm.MaxStr = string(foot[p6 : p6+int(l2)])
					pos = p6 + int(l2)
				}
			}
			chunks[ci] = chunkMeta{Offset: off, Length: uint32(clen), CRC32: crc, Zone: zm}
		}
		rgs[r] = RowGroup{RowCount: uint32(rc), Chunks: chunks}
	}

	return &Reader{
		file:      f,
		fileBytes: st.Size(),
		Schema:    schema,
		TotalRows: totalRows,
		RowGroups: rgs,
		colIndex:  colIdx,
	}, nil
}

// Close closes the reader's file handle.
func (r *Reader) Close() error {
	if r.file != nil {
		err := r.file.Close()
		r.file = nil
		return err
	}
	return nil
}

// Stats returns file and per-column byte totals.
func (r *Reader) Stats() FileStats {
	cb := make([]uint64, len(r.Schema))
	for _, rg := range r.RowGroups {
		for ci, cm := range rg.Chunks {
			cb[ci] += uint64(cm.Length)
		}
	}
	return FileStats{
		RowGroups: len(r.RowGroups),
		TotalRows: r.TotalRows,
		FileBytes: r.fileBytes,
		ColBytes:  cb,
	}
}

// ReadColumnChunk reads, CRC-verifies, and decodes column ci in RowGroup rgIdx.
func (r *Reader) ReadColumnChunk(rgIdx, ci int) (ColumnValues, error) {
	rg := r.RowGroups[rgIdx]
	cm := rg.Chunks[ci]
	raw := make([]byte, cm.Length)
	if _, err := r.file.ReadAt(raw, int64(cm.Offset)); err != nil {
		return ColumnValues{}, err
	}
	if crcx.SumCRC32(raw) != cm.CRC32 {
		return ColumnValues{}, errors.New("colx: column chunk CRC-32 mismatch")
	}
	if len(raw) == 0 {
		return ColumnValues{}, errors.New("colx: empty chunk")
	}

	rows := int(rg.RowCount)
	isNull := make([]bool, rows)
	pos := 1
	nonNullCount := rows
	if raw[0] != 0 {
		bmLen := (rows + 7) / 8
		if 1+bmLen > len(raw) {
			return ColumnValues{}, errors.New("colx: truncated null bitmap")
		}
		bm := raw[1 : 1+bmLen]
		nonNullCount = 0
		for i := 0; i < rows; i++ {
			if (bm[i>>3] & (1 << (i & 7))) != 0 {
				isNull[i] = true
			} else {
				nonNullCount++
			}
		}
		pos = 1 + bmLen
	}

	payload := raw[pos:]
	cv := ColumnValues{Type: r.Schema[ci].Type, IsNull: isNull}
	var err error
	switch cv.Type {
	case TypeTimestamp:
		cv.I64Vals, err = DeltaOfDeltaDecode(payload, nonNullCount)
	case TypeInt64:
		cv.I64Vals, err = decodeInt64Stream(payload, nonNullCount)
	case TypeFloat64:
		cv.F64Vals, err = GorillaDecode(payload, nonNullCount)
	case TypeString:
		cv.StrVals, err = decodeStringStream(payload, nonNullCount)
	}
	if err != nil {
		return ColumnValues{}, err
	}
	return cv, nil
}

// Predicate defines one WHERE filter condition.
type Predicate struct {
	Col    string
	Op     string // "=", "!=", "<", "<=", ">", ">="
	I64Val int64
	F64Val float64
	StrVal string
}

// AggSpec defines one aggregation expression.
type AggSpec struct {
	Fn    string // "count", "sum", "avg", "min", "max", "p95"
	Col   string
	Alias string
}

// QuerySpec defines a FILTER + TIME_BUCKET + GROUP BY + AGG analytical query.
type QuerySpec struct {
	Where           []Predicate
	HasTimeBucket   bool
	TimeBucketCol   string
	TimeBucketIntv  int64
	TimeBucketAlias string
	GroupBy         []string
	Aggs            []AggSpec
}

// ParseQuerySpec parses JSON query spec.
func ParseQuerySpec(data []byte) (QuerySpec, error) {
	v, err := jsonx.Parse(data, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		return QuerySpec{}, errors.New("colx: query spec must be JSON object")
	}
	var qs QuerySpec
	if wv, ok := v.ObjGet("where"); ok && wv.Kind == jsonx.KindArray {
		for _, item := range wv.Arr {
			if item.Kind != jsonx.KindObject {
				return QuerySpec{}, errors.New("colx: where predicate must be object")
			}
			cv, ok1 := item.ObjGet("col")
			ov, ok2 := item.ObjGet("op")
			vv, ok3 := item.ObjGet("val")
			if !ok1 || !ok2 || !ok3 || cv.Kind != jsonx.KindString || ov.Kind != jsonx.KindString {
				return QuerySpec{}, errors.New("colx: invalid where predicate")
			}
			p := Predicate{Col: cv.Str, Op: ov.Str}
			switch vv.Kind {
			case jsonx.KindString:
				p.StrVal = vv.Str
			case jsonx.KindNumber:
				if i64, okI := coreio.ParseInt64(vv.NumRaw); okI {
					p.I64Val = i64
					p.F64Val = float64(i64)
				} else if f64, ferr := strconv.ParseFloat(vv.NumRaw, 64); ferr == nil {
					p.F64Val = f64
				} else {
					return QuerySpec{}, errors.New("colx: invalid numeric predicate val")
				}
			default:
				return QuerySpec{}, errors.New("colx: unsupported predicate val type")
			}
			qs.Where = append(qs.Where, p)
		}
	}
	if tbv, ok := v.ObjGet("time_bucket"); ok && tbv.Kind == jsonx.KindObject {
		cv, ok1 := tbv.ObjGet("col")
		iv, ok2 := tbv.ObjGet("interval")
		av, ok3 := tbv.ObjGet("alias")
		if !ok1 || !ok2 || cv.Kind != jsonx.KindString || iv.Kind != jsonx.KindNumber {
			return QuerySpec{}, errors.New("colx: invalid time_bucket")
		}
		intv, okI := coreio.ParseInt64(iv.NumRaw)
		if !okI || intv <= 0 {
			return QuerySpec{}, errors.New("colx: time_bucket interval must be > 0")
		}
		alias := "bucket"
		if ok3 && av.Kind == jsonx.KindString && av.Str != "" {
			alias = av.Str
		}
		qs.HasTimeBucket = true
		qs.TimeBucketCol = cv.Str
		qs.TimeBucketIntv = intv
		qs.TimeBucketAlias = alias
	}
	if gbv, ok := v.ObjGet("group_by"); ok && gbv.Kind == jsonx.KindArray {
		for _, g := range gbv.Arr {
			if g.Kind == jsonx.KindString {
				qs.GroupBy = append(qs.GroupBy, g.Str)
			}
		}
	}
	if av, ok := v.ObjGet("aggs"); ok && av.Kind == jsonx.KindArray {
		for _, item := range av.Arr {
			if item.Kind != jsonx.KindObject {
				continue
			}
			fnv, ok1 := item.ObjGet("fn")
			colv, ok2 := item.ObjGet("col")
			alv, ok3 := item.ObjGet("alias")
			if !ok1 || !ok2 || !ok3 || fnv.Kind != jsonx.KindString || colv.Kind != jsonx.KindString || alv.Kind != jsonx.KindString {
				return QuerySpec{}, errors.New("colx: invalid agg spec")
			}
			qs.Aggs = append(qs.Aggs, AggSpec{
				Fn:    strings.ToLower(fnv.Str),
				Col:   colv.Str,
				Alias: alv.Str,
			})
		}
	}
	return qs, nil
}

func zoneMatches(zm ZoneMap, ct ColType, p Predicate) bool {
	if !zm.HasNonNull {
		return false
	}
	switch ct {
	case TypeTimestamp, TypeInt64:
		v := p.I64Val
		switch p.Op {
		case "=":
			return v >= zm.MinI64 && v <= zm.MaxI64
		case "!=":
			return !(zm.MinI64 == zm.MaxI64 && zm.MinI64 == v)
		case ">":
			return zm.MaxI64 > v
		case ">=":
			return zm.MaxI64 >= v
		case "<":
			return zm.MinI64 < v
		case "<=":
			return zm.MinI64 <= v
		}
	case TypeFloat64:
		v := p.F64Val
		if math.IsNaN(zm.MinF64) || math.IsNaN(zm.MaxF64) {
			return true
		}
		switch p.Op {
		case "=":
			return v >= zm.MinF64 && v <= zm.MaxF64
		case "!=":
			return !(zm.MinF64 == zm.MaxF64 && zm.MinF64 == v)
		case ">":
			return zm.MaxF64 > v
		case ">=":
			return zm.MaxF64 >= v
		case "<":
			return zm.MinF64 < v
		case "<=":
			return zm.MinF64 <= v
		}
	case TypeString:
		v := p.StrVal
		switch p.Op {
		case "=":
			return v >= zm.MinStr && v <= zm.MaxStr
		case "!=":
			return !(zm.MinStr == zm.MaxStr && zm.MinStr == v)
		case ">":
			return zm.MaxStr > v
		case ">=":
			return zm.MaxStr >= v
		case "<":
			return zm.MinStr < v
		case "<=":
			return zm.MinStr <= v
		}
	}
	return true
}

func matchPredValue(ct ColType, p Predicate, valIdx int, col ColumnValues) bool {
	switch ct {
	case TypeTimestamp, TypeInt64:
		v := col.I64Vals[valIdx]
		switch p.Op {
		case "=":
			return v == p.I64Val
		case "!=":
			return v != p.I64Val
		case ">":
			return v > p.I64Val
		case ">=":
			return v >= p.I64Val
		case "<":
			return v < p.I64Val
		case "<=":
			return v <= p.I64Val
		}
	case TypeFloat64:
		v := col.F64Vals[valIdx]
		switch p.Op {
		case "=":
			return v == p.F64Val
		case "!=":
			return v != p.F64Val
		case ">":
			return v > p.F64Val
		case ">=":
			return v >= p.F64Val
		case "<":
			return v < p.F64Val
		case "<=":
			return v <= p.F64Val
		}
	case TypeString:
		v := col.StrVals[valIdx]
		switch p.Op {
		case "=":
			return v == p.StrVal
		case "!=":
			return v != p.StrVal
		case ">":
			return v > p.StrVal
		case ">=":
			return v >= p.StrVal
		case "<":
			return v < p.StrVal
		case "<=":
			return v <= p.StrVal
		}
	}
	return false
}

// QueryResult holds Zone-Map scan stats and deterministic sorted aggregate output rows.
type QueryResult struct {
	RowGroupsTotal   int
	RowGroupsScanned int
	Rows             []*jsonx.Value
}

type aggAcc struct {
	stats  *numx.OnlineStats
	vals   []float64
	hasP95 bool
	count  int64
}

type groupState struct {
	bucket   int64
	gbVals   []string
	gbNulls  []bool
	aggs     []aggAcc
}

func floorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

// ExecuteQuery runs FILTER + TIME_BUCKET + GROUP BY + AGG with Zone-Map Row-Group pruning.
func (r *Reader) ExecuteQuery(qs QuerySpec) (QueryResult, error) {
	// Resolve column indices for needed columns ONLY (column projection!)
	needed := make([]bool, len(r.Schema))
	whereCols := make([]int, len(qs.Where))
	for i, p := range qs.Where {
		ci, ok := r.colIndex.Get(p.Col)
		if !ok {
			return QueryResult{}, errors.New("colx: unknown where col: " + p.Col)
		}
		whereCols[i] = ci
		needed[ci] = true
	}
	tbCol := -1
	if qs.HasTimeBucket {
		ci, ok := r.colIndex.Get(qs.TimeBucketCol)
		if !ok {
			return QueryResult{}, errors.New("colx: unknown time_bucket col: " + qs.TimeBucketCol)
		}
		tbCol = ci
		needed[ci] = true
	}
	gbCols := make([]int, len(qs.GroupBy))
	for i, g := range qs.GroupBy {
		ci, ok := r.colIndex.Get(g)
		if !ok {
			return QueryResult{}, errors.New("colx: unknown group_by col: " + g)
		}
		gbCols[i] = ci
		needed[ci] = true
	}
	aggCols := make([]int, len(qs.Aggs))
	for i, a := range qs.Aggs {
		if a.Col == "*" {
			aggCols[i] = -1
			continue
		}
		ci, ok := r.colIndex.Get(a.Col)
		if !ok {
			return QueryResult{}, errors.New("colx: unknown agg col: " + a.Col)
		}
		aggCols[i] = ci
		needed[ci] = true
	}

	groups := mapx.NewStringMap[*groupState]()
	var groupList []*groupState
	scanned := 0

	for rgIdx, rg := range r.RowGroups {
		prune := false
		for i, p := range qs.Where {
			ci := whereCols[i]
			if !zoneMatches(rg.Chunks[ci].Zone, r.Schema[ci].Type, p) {
				prune = true
				break
			}
		}
		if prune {
			continue
		}
		scanned++

		// Read only needed columns for this Row Group
		cols := make([]ColumnValues, len(r.Schema))
		valCursors := make([]int, len(r.Schema))
		for ci := range r.Schema {
			if !needed[ci] {
				continue
			}
			cv, err := r.ReadColumnChunk(rgIdx, ci)
			if err != nil {
				return QueryResult{}, err
			}
			cols[ci] = cv
		}

		// Track per-row non-null value index for each needed column
		for row := 0; row < int(rg.RowCount); row++ {
			rowValIdx := make([]int, len(r.Schema))
			for ci := range r.Schema {
				if !needed[ci] {
					continue
				}
				if !cols[ci].IsNull[row] {
					rowValIdx[ci] = valCursors[ci]
					valCursors[ci]++
				} else {
					rowValIdx[ci] = -1
				}
			}

			// Evaluate WHERE predicates
			matched := true
			for i, p := range qs.Where {
				ci := whereCols[i]
				vi := rowValIdx[ci]
				if vi < 0 || !matchPredValue(r.Schema[ci].Type, p, vi, cols[ci]) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}

			// Compute group key
			var bucket int64
			if qs.HasTimeBucket {
				vi := rowValIdx[tbCol]
				if vi < 0 {
					continue
				}
				ts := cols[tbCol].I64Vals[vi]
				bucket = floorDiv(ts, qs.TimeBucketIntv) * qs.TimeBucketIntv
			}
			var keyBuf strings.Builder
			if qs.HasTimeBucket {
				keyBuf.WriteString(coreio.FormatIntDecimal(bucket))
				keyBuf.WriteByte('|')
			}
			gbVals := make([]string, len(gbCols))
			gbNulls := make([]bool, len(gbCols))
			for i, ci := range gbCols {
				vi := rowValIdx[ci]
				if vi < 0 {
					gbNulls[i] = true
					keyBuf.WriteString("\x00NULL\x00|")
				} else {
					var sv string
					switch r.Schema[ci].Type {
					case TypeTimestamp, TypeInt64:
						sv = coreio.FormatIntDecimal(cols[ci].I64Vals[vi])
					case TypeFloat64:
						sv = strconv.FormatFloat(cols[ci].F64Vals[vi], 'g', -1, 64)
					case TypeString:
						sv = cols[ci].StrVals[vi]
					}
					gbVals[i] = sv
					keyBuf.WriteString(sv)
					keyBuf.WriteByte('|')
				}
			}
			gk := keyBuf.String()
			gs, ok := groups.Get(gk)
			if !ok {
				aggs := make([]aggAcc, len(qs.Aggs))
				for i, a := range qs.Aggs {
					aggs[i] = aggAcc{
						stats:  numx.NewOnlineStats(),
						hasP95: a.Fn == "p95",
					}
				}
				gs = &groupState{
					bucket:  bucket,
					gbVals:  gbVals,
					gbNulls: gbNulls,
					aggs:    aggs,
				}
				groups.Put(gk, gs)
				groupList = append(groupList, gs)
			}

			// Update aggregates
			for i, a := range qs.Aggs {
				if a.Col == "*" {
					gs.aggs[i].count++
					continue
				}
				ci := aggCols[i]
				vi := rowValIdx[ci]
				if vi < 0 {
					continue
				}
				gs.aggs[i].count++
				var f float64
				switch r.Schema[ci].Type {
				case TypeTimestamp, TypeInt64:
					f = float64(cols[ci].I64Vals[vi])
				case TypeFloat64:
					f = cols[ci].F64Vals[vi]
				}
				gs.aggs[i].stats.Update(f)
				if gs.aggs[i].hasP95 {
					gs.aggs[i].vals = append(gs.aggs[i].vals, f)
				}
			}
		}
	}

	sortx.SortStable(groupList, func(a, b *groupState) int {
		if qs.HasTimeBucket && a.bucket != b.bucket {
			if a.bucket < b.bucket {
				return -1
			}
			return 1
		}
		for i := range a.gbVals {
			if a.gbNulls[i] != b.gbNulls[i] {
				if a.gbNulls[i] {
					return -1
				}
				return 1
			}
			if c := coreio.CompareStrings(a.gbVals[i], b.gbVals[i]); c != 0 {
				return c
			}
		}
		return 0
	})

	rowsOut := make([]*jsonx.Value, 0, len(groupList))
	for _, gs := range groupList {
		obj := jsonx.ObjectVal()
		if qs.HasTimeBucket {
			obj.ObjSet(qs.TimeBucketAlias, jsonx.IntVal(gs.bucket))
		}
		for i, gName := range qs.GroupBy {
			if gs.gbNulls[i] {
				obj.ObjSet(gName, jsonx.Null())
			} else {
				obj.ObjSet(gName, jsonx.StringVal(gs.gbVals[i]))
			}
		}
		for i, a := range qs.Aggs {
			acc := &gs.aggs[i]
			switch a.Fn {
			case "count":
				obj.ObjSet(a.Alias, jsonx.IntVal(acc.count))
			case "sum":
				if acc.count == 0 {
					obj.ObjSet(a.Alias, jsonx.Null())
				} else {
					obj.ObjSet(a.Alias, jsonx.FloatVal(acc.stats.Sum()))
				}
			case "avg":
				if acc.count == 0 {
					obj.ObjSet(a.Alias, jsonx.Null())
				} else {
					obj.ObjSet(a.Alias, jsonx.FloatVal(acc.stats.Mean))
				}
			case "min":
				if acc.count == 0 {
					obj.ObjSet(a.Alias, jsonx.Null())
				} else {
					obj.ObjSet(a.Alias, jsonx.FloatVal(acc.stats.Min))
				}
			case "max":
				if acc.count == 0 {
					obj.ObjSet(a.Alias, jsonx.Null())
				} else {
					obj.ObjSet(a.Alias, jsonx.FloatVal(acc.stats.Max))
				}
			case "p95":
				if acc.count == 0 {
					obj.ObjSet(a.Alias, jsonx.Null())
				} else {
					numx.SortFloats(acc.vals)
					obj.ObjSet(a.Alias, jsonx.FloatVal(numx.QuantileSorted(acc.vals, 0.95)))
				}
			}
		}
		rowsOut = append(rowsOut, obj)
	}

	return QueryResult{
		RowGroupsTotal:   len(r.RowGroups),
		RowGroupsScanned: scanned,
		Rows:             rowsOut,
	}, nil
}

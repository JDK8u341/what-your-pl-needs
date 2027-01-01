package sheetx

import (
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

const (
	MaxCols = 702    // A .. ZZ (26 + 26*26 = 702)
	MaxRows = 99999  // 1 .. 99999
)

// CellID identifies a normalized spreadsheet cell (1-based Col, 1-based Row).
type CellID struct {
	Col int
	Row int
}

// String formats CellID in canonical uppercase A1 notation.
func (c CellID) String() string {
	if c.Col <= 0 || c.Row <= 0 {
		return "#REF!"
	}
	var colBuf [4]byte
	n := c.Col
	pos := len(colBuf)
	for n > 0 {
		n--
		pos--
		colBuf[pos] = byte('A' + (n % 26))
		n /= 26
	}
	return string(colBuf[pos:]) + coreio.FormatUintDecimal(uint64(c.Row))
}

// Key returns a dense integer key for fast mapx/table indexing.
func (c CellID) Key() uint64 {
	return (uint64(uint32(c.Row)) << 16) | uint64(uint16(c.Col))
}

// ParseCellRef parses an A1-style reference with optional '$' anchors (e.g. "$A$1", "ZZ99999").
func ParseCellRef(s string) (CellID, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return CellID{}, false
	}
	i := 0
	if i < len(s) && s[i] == '$' {
		i++
	}
	colStart := i
	for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
		i++
	}
	colLen := i - colStart
	if colLen < 1 || colLen > 2 {
		return CellID{}, false
	}
	col := 0
	for j := colStart; j < i; j++ {
		ch := s[j]
		if ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		col = col*26 + int(ch-'A'+1)
	}
	if col < 1 || col > MaxCols {
		return CellID{}, false
	}
	if i < len(s) && s[i] == '$' {
		i++
	}
	if i >= len(s) {
		return CellID{}, false
	}
	rowStr := s[i:]
	for j := 0; j < len(rowStr); j++ {
		if rowStr[j] < '0' || rowStr[j] > '9' {
			return CellID{}, false
		}
	}
	row, err := strconv.Atoi(rowStr)
	if err != nil || row < 1 || row > MaxRows {
		return CellID{}, false
	}
	return CellID{Col: col, Row: row}, true
}

// RangeRef represents a rectangular cell range Start:End.
type RangeRef struct {
	Start CellID
	End   CellID
}

// ParseRangeRef parses "A1:C10" (normalizing min/max corners).
func ParseRangeRef(s string) (RangeRef, bool) {
	colon := strings.IndexByte(s, ':')
	if colon < 0 {
		return RangeRef{}, false
	}
	a, ok1 := ParseCellRef(s[:colon])
	b, ok2 := ParseRangeRefEnd(s[colon+1:])
	if !ok1 || !ok2 {
		return RangeRef{}, false
	}
	if a.Col > b.Col {
		a.Col, b.Col = b.Col, a.Col
	}
	if a.Row > b.Row {
		a.Row, b.Row = b.Row, a.Row
	}
	return RangeRef{Start: a, End: b}, true
}

func ParseRangeRefEnd(s string) (CellID, bool) {
	return ParseCellRef(s)
}

// ValueKind identifies spreadsheet cell value variants.
type ValueKind uint8

const (
	ValEmpty ValueKind = iota
	ValNumber
	ValString
	ValBool
	ValError
)

// CellValue holds an evaluated spreadsheet value.
type CellValue struct {
	Kind ValueKind
	Num  float64
	Str  string
	Bool bool
	Err  string
}

func EmptyVal() CellValue           { return CellValue{Kind: ValEmpty} }
func NumberVal(f float64) CellValue { return CellValue{Kind: ValNumber, Num: f} }
func StringVal(s string) CellValue  { return CellValue{Kind: ValString, Str: s} }
func BoolVal(b bool) CellValue      { return CellValue{Kind: ValBool, Bool: b} }
func ErrorVal(e string) CellValue   { return CellValue{Kind: ValError, Err: e} }

// Equal compares two CellValues for Early Cutoff equivalence.
func (v CellValue) Equal(o CellValue) bool {
	if v.Kind != o.Kind {
		return false
	}
	switch v.Kind {
	case ValEmpty:
		return true
	case ValNumber:
		return v.Num == o.Num
	case ValString:
		return v.Str == o.Str
	case ValBool:
		return v.Bool == o.Bool
	case ValError:
		return v.Err == o.Err
	default:
		return false
	}
}

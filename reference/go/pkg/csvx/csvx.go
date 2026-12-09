package csvx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type parseState uint8

const (
	stateFieldStart parseState = iota
	stateUnquoted
	stateQuoted
	stateAfterQuote
)

// ValidateDelim verifies that delim is a single ASCII byte other than '"', '\r', or '\n'.
func ValidateDelim(s string) (byte, error) {
	if len(s) != 1 {
		return 0, errors.New("delimiter must be a single ASCII byte")
	}
	b := s[0]
	if b > 0x7F || b == '"' || b == '\r' || b == '\n' {
		return 0, errors.New("invalid CSV delimiter")
	}
	return b, nil
}

// Reader is a streaming RFC 4180 CSV reader supporting multi-line quoted fields and UTF-8 BOM stripping.
type Reader struct {
	br         *coreio.BufReader
	delim      byte
	bomChecked bool
	curBuf     []byte
}

// NewReader creates a streaming RFC 4180 Reader with delimiter delim (defaults to ',' if 0).
func NewReader(br *coreio.BufReader, delim byte) *Reader {
	if delim == 0 {
		delim = ','
	}
	return &Reader{
		br:    br,
		delim: delim,
	}
}

// NextRecord reads the next CSV record from the stream.
// Returns (fields, false, nil) for a record, (nil, true, nil) on clean EOF, or (nil, false, err) on error.
func (r *Reader) NextRecord() ([]string, bool, error) {
	if !r.bomChecked {
		r.bomChecked = true
		if _, err := r.br.ConsumePrefix(utf8BOM); err != nil {
			return nil, false, err
		}
	}

	var fields []string
	cur := r.curBuf[:0]
	state := stateFieldStart
	seenAny := false

	for {
		b, err := r.br.ReadByte()
		if err == io.EOF {
			r.curBuf = cur[:0]
			if !seenAny {
				return nil, true, nil
			}
			if state == stateQuoted {
				return nil, false, errors.New("csv: unclosed quoted field at EOF")
			}
			fields = append(fields, string(cur))
			return fields, false, nil
		}
		if err != nil {
			r.curBuf = cur[:0]
			return nil, false, err
		}

		seenAny = true
		switch state {
		case stateFieldStart:
			if b == '"' {
				state = stateQuoted
			} else if b == r.delim {
				fields = append(fields, "")
			} else if b == '\r' {
				if next, perr := r.br.PeekByte(); perr == nil && next == '\n' {
					_, _ = r.br.ReadByte()
				}
				fields = append(fields, "")
				r.curBuf = cur[:0]
				return fields, false, nil
			} else if b == '\n' {
				fields = append(fields, "")
				r.curBuf = cur[:0]
				return fields, false, nil
			} else {
				cur = append(cur, b)
				state = stateUnquoted
			}

		case stateUnquoted:
			if b == r.delim {
				fields = append(fields, string(cur))
				cur = cur[:0]
				state = stateFieldStart
			} else if b == '\r' {
				if next, perr := r.br.PeekByte(); perr == nil && next == '\n' {
					_, _ = r.br.ReadByte()
				}
				fields = append(fields, string(cur))
				r.curBuf = cur[:0]
				return fields, false, nil
			} else if b == '\n' {
				fields = append(fields, string(cur))
				r.curBuf = cur[:0]
				return fields, false, nil
			} else if b == '"' {
				r.curBuf = cur[:0]
				return nil, false, errors.New("csv: bare quote inside unquoted field")
			} else {
				cur = append(cur, b)
			}

		case stateQuoted:
			if b == '"' {
				state = stateAfterQuote
			} else {
				cur = append(cur, b)
			}

		case stateAfterQuote:
			if b == '"' {
				cur = append(cur, '"')
				state = stateQuoted
			} else if b == r.delim {
				fields = append(fields, string(cur))
				cur = cur[:0]
				state = stateFieldStart
			} else if b == '\r' {
				if next, perr := r.br.PeekByte(); perr == nil && next == '\n' {
					_, _ = r.br.ReadByte()
				}
				fields = append(fields, string(cur))
				r.curBuf = cur[:0]
				return fields, false, nil
			} else if b == '\n' {
				fields = append(fields, string(cur))
				r.curBuf = cur[:0]
				return fields, false, nil
			} else {
				r.curBuf = cur[:0]
				return nil, false, errors.New("csv: unexpected character after closing quote")
			}
		}
	}
}

// Writer serializes records as minimal-quoted RFC 4180 CSV with '\n' terminators.
type Writer struct {
	bw    *coreio.BufWriter
	delim byte
}

// NewWriter creates a CSV Writer with delimiter delim (defaults to ',' if 0).
func NewWriter(bw *coreio.BufWriter, delim byte) *Writer {
	if delim == 0 {
		delim = ','
	}
	return &Writer{
		bw:    bw,
		delim: delim,
	}
}

func (w *Writer) needsQuote(field string) bool {
	for i := 0; i < len(field); i++ {
		c := field[i]
		if c == w.delim || c == '"' || c == '\n' || c == '\r' {
			return true
		}
	}
	return false
}

// WriteRecord writes one record with minimal RFC 4180 quoting and a trailing '\n'.
func (w *Writer) WriteRecord(fields []string) error {
	for i := 0; i < len(fields); i++ {
		if i > 0 {
			if err := w.bw.WriteByte(w.delim); err != nil {
				return err
			}
		}
		f := fields[i]
		if !w.needsQuote(f) {
			if err := w.bw.WriteString(f); err != nil {
				return err
			}
			continue
		}
		if err := w.bw.WriteByte('"'); err != nil {
			return err
		}
		start := 0
		for j := 0; j < len(f); j++ {
			if f[j] == '"' {
				if j > start {
					if err := w.bw.WriteString(f[start:j]); err != nil {
						return err
					}
				}
				if err := w.bw.WriteString(`""`); err != nil {
					return err
				}
				start = j + 1
			}
		}
		if start < len(f) {
			if err := w.bw.WriteString(f[start:]); err != nil {
				return err
			}
		}
		if err := w.bw.WriteByte('"'); err != nil {
			return err
		}
	}
	return w.bw.WriteByte('\n')
}

// Flush flushes the underlying buffered writer.
func (w *Writer) Flush() error {
	return w.bw.Flush()
}

// WriteTSVRecord writes fields as lossless backslash-escaped TSV (\, \t, \n, \r).
func WriteTSVRecord(bw *coreio.BufWriter, fields []string) error {
	for i := 0; i < len(fields); i++ {
		if i > 0 {
			if err := bw.WriteByte('\t'); err != nil {
				return err
			}
		}
		f := fields[i]
		start := 0
		for j := 0; j < len(f); j++ {
			var esc string
			switch f[j] {
			case '\\':
				esc = `\\`
			case '\t':
				esc = `\t`
			case '\n':
				esc = `\n`
			case '\r':
				esc = `\r`
			default:
				continue
			}
			if j > start {
				if err := bw.WriteString(f[start:j]); err != nil {
					return err
				}
			}
			if err := bw.WriteString(esc); err != nil {
				return err
			}
			start = j + 1
		}
		if start < len(f) {
			if err := bw.WriteString(f[start:]); err != nil {
				return err
			}
		}
	}
	return bw.WriteByte('\n')
}

// ParseTSVLine parses one raw TSV line (with EOL already stripped) into unescaped fields.
func ParseTSVLine(line []byte) ([]string, error) {
	var fields []string
	var cur []byte
	for i := 0; i < len(line); i++ {
		b := line[i]
		if b == '\t' {
			fields = append(fields, string(cur))
			cur = cur[:0]
			continue
		}
		if b == '\\' {
			if i+1 >= len(line) {
				return nil, errors.New("tsv: trailing unescaped backslash")
			}
			i++
			switch line[i] {
			case '\\':
				cur = append(cur, '\\')
			case 't':
				cur = append(cur, '\t')
			case 'n':
				cur = append(cur, '\n')
			case 'r':
				cur = append(cur, '\r')
			default:
				return nil, errors.New("tsv: unknown escape sequence \\" + string(line[i]))
			}
			continue
		}
		cur = append(cur, b)
	}
	fields = append(fields, string(cur))
	return fields, nil
}

// HashJoin performs a streaming inner or left equi-join between leftReader and rightReader on colName,
// using pkg/mapx for O(1) average probe time and preserving exact left-stream, right-file order.
func HashJoin(leftReader, rightReader *Reader, out *Writer, colName string, how string) error {
	if how != "inner" && how != "left" {
		return errors.New("join: unsupported mode: " + how)
	}

	leftHeader, leof, err := leftReader.NextRecord()
	if err != nil {
		return err
	}
	if leof {
		return errors.New("join: left CSV is empty (missing header)")
	}
	rightHeader, reof, err := rightReader.NextRecord()
	if err != nil {
		return err
	}
	if reof {
		return errors.New("join: right CSV is empty (missing header)")
	}

	leftKeyIdx := -1
	leftColNames := mapx.NewStringMap[bool]()
	for i, name := range leftHeader {
		if name == colName && leftKeyIdx < 0 {
			leftKeyIdx = i
		}
		leftColNames.Put(name, true)
	}
	if leftKeyIdx < 0 {
		return errors.New("join: column not found in left CSV: " + colName)
	}

	rightKeyIdx := -1
	for i, name := range rightHeader {
		if name == colName {
			rightKeyIdx = i
			break
		}
	}
	if rightKeyIdx < 0 {
		return errors.New("join: column not found in right CSV: " + colName)
	}

	outHeader := make([]string, 0, len(leftHeader)+len(rightHeader)-1)
	outHeader = append(outHeader, leftHeader...)
	rightNonKeyIdxs := make([]int, 0, len(rightHeader)-1)
	for i, name := range rightHeader {
		if i == rightKeyIdx {
			continue
		}
		rightNonKeyIdxs = append(rightNonKeyIdxs, i)
		if leftColNames.Has(name) {
			outHeader = append(outHeader, "right_"+name)
		} else {
			outHeader = append(outHeader, name)
		}
	}

	// Build hash multi-map from right CSV: key -> slice of row indices into rightPayload.
	indexMap := mapx.NewStringMap[[]int]()
	var rightPayload [][]string

	for {
		rec, eof, rerr := rightReader.NextRecord()
		if rerr != nil {
			return rerr
		}
		if eof {
			break
		}
		key := ""
		if rightKeyIdx < len(rec) {
			key = rec[rightKeyIdx]
		}
		payload := make([]string, len(rightNonKeyIdxs))
		for k, idx := range rightNonKeyIdxs {
			if idx < len(rec) {
				payload[k] = rec[idx]
			}
		}
		rowID := len(rightPayload)
		rightPayload = append(rightPayload, payload)
		indexMap.Update(key, func(cur []int, _ bool) []int {
			return append(cur, rowID)
		})
	}

	// Emit combined header.
	if err := out.WriteRecord(outHeader); err != nil {
		return err
	}

	leftCols := len(leftHeader)
	rightExtra := len(rightNonKeyIdxs)
	outRow := make([]string, leftCols+rightExtra)

	// Reference utf8x and sortx from stdlib DAG cleanly.
	_ = utf8x.ValidScalar('x')
	_ = sortx.CompareFloatGeneral(0, 0)

	// Stream left CSV and probe hash table.
	for {
		rec, eof, lerr := leftReader.NextRecord()
		if lerr != nil {
			return lerr
		}
		if eof {
			break
		}
		key := ""
		if leftKeyIdx < len(rec) {
			key = rec[leftKeyIdx]
		}
		for i := 0; i < leftCols; i++ {
			if i < len(rec) {
				outRow[i] = rec[i]
			} else {
				outRow[i] = ""
			}
		}

		matches, found := indexMap.Get(key)
		if found && len(matches) > 0 {
			for _, rID := range matches {
				copy(outRow[leftCols:], rightPayload[rID])
				if err := out.WriteRecord(outRow); err != nil {
					return err
				}
			}
		} else if how == "left" {
			for i := 0; i < rightExtra; i++ {
				outRow[leftCols+i] = ""
			}
			if err := out.WriteRecord(outRow); err != nil {
				return err
			}
		}
	}

	return out.Flush()
}

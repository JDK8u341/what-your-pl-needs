package coreio

import (
	"bytes"
	"io"
	"math"
	"testing"
)

type trickReader struct {
	chunks [][]byte
	idx    int
	eofOn  bool
}

func (r *trickReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	c := r.chunks[r.idx]
	r.idx++
	n := copy(p, c)
	if r.eofOn && r.idx == len(r.chunks) {
		return n, io.EOF
	}
	return n, nil
}

func TestBufReaderLineAndChunk(t *testing.T) {
	tr := &trickReader{
		chunks: [][]byte{
			[]byte("hel"),
			[]byte("lo\nwor"),
			[]byte("ld\r\nlast"),
		},
		eofOn: true,
	}
	br := NewBufReaderSize(tr, 64)

	wantLines := []string{"hello\n", "world\r\n", "last"}
	for i, want := range wantLines {
		got, err := br.ReadLine()
		if err != nil {
			t.Fatalf("line %d: unexpected err: %v", i, err)
		}
		if string(got) != want {
			t.Fatalf("line %d: got %q, want %q", i, string(got), want)
		}
	}
	if _, err := br.ReadLine(); err != io.EOF {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}

func TestConsumePrefixBOM(t *testing.T) {
	bom := []byte{0xEF, 0xBB, 0xBF}
	br := NewBufReader(bytes.NewReader(append(append([]byte{}, bom...), []byte("a,b\n")...)))
	ok, err := br.ConsumePrefix(bom)
	if err != nil || !ok {
		t.Fatalf("ConsumePrefix(BOM) = (%v, %v), want (true, nil)", ok, err)
	}
	line, err := br.ReadLine()
	if err != nil || string(line) != "a,b\n" {
		t.Fatalf("after BOM got (%q, %v)", string(line), err)
	}

	br2 := NewBufReader(bytes.NewReader([]byte{0xEF, 0xBB, 'x'}))
	ok2, err2 := br2.ConsumePrefix(bom)
	if err2 != nil || ok2 {
		t.Fatalf("ConsumePrefix(non-BOM) = (%v, %v), want (false, nil)", ok2, err2)
	}
	all, err := br2.ReadAllBounded(16)
	if err != nil || !EqualBytes(all, []byte{0xEF, 0xBB, 'x'}) {
		t.Fatalf("non-BOM bytes corrupted: %x, %v", all, err)
	}
}

func TestBufWriterShortWrites(t *testing.T) {
	var dst bytes.Buffer
	bw := NewBufWriterSize(&dst, 64)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 20)
	if err := bw.WriteString(string(payload)); err != nil {
		t.Fatal(err)
	}
	if err := bw.WriteByte('\n'); err != nil {
		t.Fatal(err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	want := append(payload, '\n')
	if !bytes.Equal(dst.Bytes(), want) {
		t.Fatalf("BufWriter mismatch: len %d vs %d", dst.Len(), len(want))
	}
}

func TestNumericFormatAndParse(t *testing.T) {
	if got := FormatUintDecimal(0); got != "0" {
		t.Fatalf("FormatUintDecimal(0) = %q", got)
	}
	if got := FormatUintDecimal(math.MaxUint64); got != "18446744073709551615" {
		t.Fatalf("FormatUintDecimal(MaxUint64) = %q", got)
	}
	if got := FormatIntDecimal(math.MinInt64); got != "-9223372036854775808" {
		t.Fatalf("FormatIntDecimal(MinInt64) = %q", got)
	}
	if v, ok := ParseInt64("-9223372036854775808"); !ok || v != math.MinInt64 {
		t.Fatalf("ParseInt64(MinInt64) = (%d, %v)", v, ok)
	}
	if _, ok := ParseInt64("-9223372036854775809"); ok {
		t.Fatalf("expected overflow for MinInt64-1")
	}
	if _, ok := ParseInt64("9223372036854775808"); ok {
		t.Fatalf("expected overflow for MaxInt64+1")
	}
	if v, ok := ParseUint64("18446744073709551615"); !ok || v != math.MaxUint64 {
		t.Fatalf("ParseUint64(MaxUint64) = (%d, %v)", v, ok)
	}
	if _, ok := ParseUint64("18446744073709551616"); ok {
		t.Fatalf("expected overflow for MaxUint64+1")
	}
}

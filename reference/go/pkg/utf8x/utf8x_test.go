package utf8x

import (
	"bytes"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestBoundaryScalarsAndEncodeDecode(t *testing.T) {
	boundaries := []struct {
		r    uint32
		want []byte
	}{
		{0x0000, []byte{0x00}},
		{0x007F, []byte{0x7F}},
		{0x0080, []byte{0xC2, 0x80}},
		{0x07FF, []byte{0xDF, 0xBF}},
		{0x0800, []byte{0xE0, 0xA0, 0x80}},
		{0xD7FF, []byte{0xED, 0x9F, 0xBF}},
		{0xE000, []byte{0xEE, 0x80, 0x80}},
		{0xFFFF, []byte{0xEF, 0xBF, 0xBF}},
		{0x10000, []byte{0xF0, 0x90, 0x80, 0x80}},
		{0x10FFFF, []byte{0xF4, 0x8F, 0xBF, 0xBF}},
	}
	var buf [4]byte
	for _, tc := range boundaries {
		n := EncodeRune(tc.r, buf[:])
		if n != len(tc.want) || !bytes.Equal(buf[:n], tc.want) {
			t.Fatalf("EncodeRune(U+%X) = %x, want %x", tc.r, buf[:n], tc.want)
		}
		r, w, ok := DecodeNext(tc.want)
		if !ok || w != len(tc.want) || r != tc.r {
			t.Fatalf("DecodeNext(%x) = (U+%X, %d, %v), want (U+%X, %d, true)", tc.want, r, w, ok, tc.r, len(tc.want))
		}
		if !Validate(tc.want) {
			t.Fatalf("Validate(%x) = false", tc.want)
		}
	}
}

func TestMaximalSubpartAndMarkusKuhnVectors(t *testing.T) {
	cases := []struct {
		name        string
		in          []byte
		wantOut     string
		wantChars   uint64
		wantInvalid uint64
	}{
		{"overlong_2b", []byte{0xC0, 0xAF}, "\uFFFD\uFFFD", 2, 2},
		{"overlong_3b", []byte{0xE0, 0x80, 0xAF}, "\uFFFD\uFFFD\uFFFD", 3, 3},
		{"overlong_4b", []byte{0xF0, 0x80, 0x80, 0xAF}, "\uFFFD\uFFFD\uFFFD\uFFFD", 4, 4},
		{"overlong_c1bf", []byte{0xC1, 0xBF}, "\uFFFD\uFFFD", 2, 2},
		{"overlong_e09fbf", []byte{0xE0, 0x9F, 0xBF}, "\uFFFD\uFFFD\uFFFD", 3, 3},
		{"overlong_f08fbfbf", []byte{0xF0, 0x8F, 0xBF, 0xBF}, "\uFFFD\uFFFD\uFFFD\uFFFD", 4, 4},
		{"surrogate_d800", []byte{0xED, 0xA0, 0x80}, "\uFFFD\uFFFD\uFFFD", 3, 3},
		{"surrogate_dfff", []byte{0xED, 0xBF, 0xBF}, "\uFFFD\uFFFD\uFFFD", 3, 3},
		{"paired_surrogates", []byte{0xED, 0xA0, 0x80, 0xED, 0xB0, 0x80}, "\uFFFD\uFFFD\uFFFD\uFFFD\uFFFD\uFFFD", 6, 6},
		{"oob_110000", []byte{0xF4, 0x90, 0x80, 0x80}, "\uFFFD\uFFFD\uFFFD\uFFFD", 4, 4},
		{"oob_f5", []byte{0xF5, 0x80, 0x80, 0x80}, "\uFFFD\uFFFD\uFFFD\uFFFD", 4, 4},
		{"fe_ff", []byte{0xFE, 0xFF}, "\uFFFD\uFFFD", 2, 2},
		{"truncated_4b_resync", []byte{0xF0, 0x90, 0x80, 'A'}, "\uFFFDA", 2, 1},
		{"truncated_3b_eof", []byte{0xE2, 0x82}, "\uFFFD", 1, 1},
		{"lone_cont", []byte{0x80, 0x80}, "\uFFFD\uFFFD", 2, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if Validate(tc.in) {
				t.Fatalf("Validate(%x) unexpectedly returned true", tc.in)
			}
			// Test both full-chunk and 1-byte-at-a-time streaming to verify chunk-boundary invariance.
			for _, step := range []int{len(tc.in), 1} {
				var out bytes.Buffer
				bw := coreio.NewBufWriter(&out)
				san := NewStreamSanitizer()
				for i := 0; i < len(tc.in); i += step {
					end := i + step
					if end > len(tc.in) {
						end = len(tc.in)
					}
					if err := san.FeedChunk(tc.in[i:end], bw); err != nil {
						t.Fatal(err)
					}
				}
				if err := san.Finish(bw); err != nil {
					t.Fatal(err)
				}
				if err := bw.Flush(); err != nil {
					t.Fatal(err)
				}
				st := san.Stats()
				if out.String() != tc.wantOut || st.Chars != tc.wantChars || st.Invalid != tc.wantInvalid || st.Bytes != uint64(len(tc.in)) {
					t.Fatalf("step=%d: got out=%q stats=%+v, want out=%q chars=%d invalid=%d",
						step, out.String(), st, tc.wantOut, tc.wantChars, tc.wantInvalid)
				}
			}
		})
	}
}

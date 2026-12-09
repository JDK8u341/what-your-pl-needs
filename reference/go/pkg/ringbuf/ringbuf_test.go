package ringbuf

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestByteRingWrapAndLargeCap(t *testing.T) {
	r := NewByteRing(5)
	r.Write([]byte("ab"))
	if string(r.Bytes()) != "ab" {
		t.Fatalf("got %q, want ab", string(r.Bytes()))
	}
	r.Write([]byte("cdefg"))
	if string(r.Bytes()) != "cdefg" {
		t.Fatalf("got %q, want cdefg", string(r.Bytes()))
	}
	r.Write([]byte("hi"))
	if string(r.Bytes()) != "efghi" {
		t.Fatalf("got %q, want efghi", string(r.Bytes()))
	}
	r.Write([]byte("0123456789"))
	if string(r.Bytes()) != "56789" {
		t.Fatalf("got %q, want 56789", string(r.Bytes()))
	}

	// Test lazy large-cap ByteRing (> 65536).
	big := NewByteRing(100000)
	big.Write(bytes.Repeat([]byte("A"), 50000))
	big.Write(bytes.Repeat([]byte("B"), 60000))
	got := big.Bytes()
	if len(got) != 100000 || !bytes.Equal(got[:40000], bytes.Repeat([]byte("A"), 40000)) || !bytes.Equal(got[40000:], bytes.Repeat([]byte("B"), 60000)) {
		t.Fatalf("large ByteRing wrap failed: len=%d", len(got))
	}
}

func TestHeadTailWindows(t *testing.T) {
	in := "1\n2\n3\n4\n5"

	check := func(name string, fn func(*coreio.BufReader, *coreio.BufWriter) error, want string) {
		t.Helper()
		var out bytes.Buffer
		bw := coreio.NewBufWriter(&out)
		if err := fn(coreio.NewBufReader(strings.NewReader(in)), bw); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := bw.Flush(); err != nil {
			t.Fatalf("%s flush: %v", name, err)
		}
		if out.String() != want {
			t.Fatalf("%s: got %q, want %q", name, out.String(), want)
		}
	}

	check("head -n 2", func(r *coreio.BufReader, w *coreio.BufWriter) error { return HeadLines(r, w, 2) }, "1\n2\n")
	check("head -n 0", func(r *coreio.BufReader, w *coreio.BufWriter) error { return HeadLines(r, w, 0) }, "")
	check("head -c 4", func(r *coreio.BufReader, w *coreio.BufWriter) error { return HeadBytes(r, w, 4) }, "1\n2\n")
	check("tail -n 2", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailLines(r, w, 2) }, "4\n5")
	check("tail -n 0", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailLines(r, w, 0) }, "")
	check("tail -n +3", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailLinesFrom(r, w, 3) }, "3\n4\n5")
	check("tail -n +0", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailLinesFrom(r, w, 0) }, in)
	check("tail -n +99", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailLinesFrom(r, w, 99) }, "")
	check("tail -c 3", func(r *coreio.BufReader, w *coreio.BufWriter) error { return TailBytes(r, w, 3) }, "4\n5")
}

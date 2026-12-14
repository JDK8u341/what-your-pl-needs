package deflatex

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestRoundTripRawGzipZlibAndStdlibInterop(t *testing.T) {
	corpus := []byte(strings.Repeat("The quick brown fox jumps over the lazy dog. 0123456789 ABCDEF!\n", 1024))
	samples := [][]byte{
		nil,
		[]byte("hello"),
		bytes.Repeat([]byte("A"), 50000), // overlapping RLE distance=1
		corpus,
	}

	for _, lvl := range []int{0, 1, 6} {
		for idx, src := range samples {
			// Raw
			var compRaw, decRaw bytes.Buffer
			if err := CompressRaw(coreio.NewBufReader(bytes.NewReader(src)), coreio.NewBufWriter(&compRaw), lvl); err != nil {
				t.Fatalf("raw compress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			if err := DecompressRaw(coreio.NewBufReader(bytes.NewReader(compRaw.Bytes())), coreio.NewBufWriter(&decRaw), 0); err != nil {
				t.Fatalf("raw decompress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			if !bytes.Equal(decRaw.Bytes(), src) {
				t.Fatalf("raw mismatch lvl=%d idx=%d", lvl, idx)
			}

			// Gzip + stdlib interop
			var compGz, decGz bytes.Buffer
			if err := CompressGzip(coreio.NewBufReader(bytes.NewReader(src)), coreio.NewBufWriter(&compGz), lvl); err != nil {
				t.Fatalf("gzip compress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			gzr, err := gzip.NewReader(bytes.NewReader(compGz.Bytes()))
			if err != nil {
				t.Fatalf("stdlib gzip.NewReader lvl=%d idx=%d: %v", lvl, idx, err)
			}
			stdOut, err := io.ReadAll(gzr)
			_ = gzr.Close()
			if err != nil || !bytes.Equal(stdOut, src) {
				t.Fatalf("stdlib gzip interop mismatch lvl=%d idx=%d: err=%v", lvl, idx, err)
			}
			if err := DecompressGzip(coreio.NewBufReader(bytes.NewReader(compGz.Bytes())), coreio.NewBufWriter(&decGz), 0); err != nil {
				t.Fatalf("gzip decompress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			if !bytes.Equal(decGz.Bytes(), src) {
				t.Fatalf("gzip mismatch lvl=%d idx=%d", lvl, idx)
			}

			// Zlib + stdlib interop
			var compZl, decZl bytes.Buffer
			if err := CompressZlib(coreio.NewBufReader(bytes.NewReader(src)), coreio.NewBufWriter(&compZl), lvl); err != nil {
				t.Fatalf("zlib compress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			zlr, err := zlib.NewReader(bytes.NewReader(compZl.Bytes()))
			if err != nil {
				t.Fatalf("stdlib zlib.NewReader lvl=%d idx=%d: %v", lvl, idx, err)
			}
			stdZlOut, err := io.ReadAll(zlr)
			_ = zlr.Close()
			if err != nil || !bytes.Equal(stdZlOut, src) {
				t.Fatalf("stdlib zlib interop mismatch lvl=%d idx=%d: err=%v", lvl, idx, err)
			}
			if err := DecompressZlib(coreio.NewBufReader(bytes.NewReader(compZl.Bytes())), coreio.NewBufWriter(&decZl), 0); err != nil {
				t.Fatalf("zlib decompress lvl=%d idx=%d: %v", lvl, idx, err)
			}
			if !bytes.Equal(decZl.Bytes(), src) {
				t.Fatalf("zlib mismatch lvl=%d idx=%d", lvl, idx)
			}
		}
	}

	// Verify ratio >= 2.2x on 64KB prose at level 6
	var comp bytes.Buffer
	if err := CompressGzip(coreio.NewBufReader(bytes.NewReader(corpus)), coreio.NewBufWriter(&comp), 6); err != nil {
		t.Fatal(err)
	}
	if float64(len(corpus))/float64(comp.Len()) < 2.2 {
		t.Fatalf("compression ratio too low: orig=%d comp=%d", len(corpus), comp.Len())
	}
}

func TestMultiMemberGzipAndZipBombCap(t *testing.T) {
	// 3 concatenated stdlib gzip members (with empty middle member)
	var multi bytes.Buffer
	for _, part := range []string{"hello ", "", "world!"} {
		w := gzip.NewWriter(&multi)
		w.Name = "test.txt"
		w.Comment = "note"
		w.Extra = []byte{1, 2, 3, 4}
		_, _ = w.Write([]byte(part))
		_ = w.Close()
	}
	var out bytes.Buffer
	if err := DecompressGzip(coreio.NewBufReader(bytes.NewReader(multi.Bytes())), coreio.NewBufWriter(&out), 0); err != nil {
		t.Fatalf("multi-member gzip failed: %v", err)
	}
	if out.String() != "hello world!" {
		t.Fatalf("got %q, want 'hello world!'", out.String())
	}

	// Zip-bomb 2 MB of zeros aborted at 65536 bytes
	var bomb bytes.Buffer
	gw := gzip.NewWriter(&bomb)
	_, _ = gw.Write(make([]byte, 2*1024*1024))
	_ = gw.Close()
	var capped bytes.Buffer
	if err := DecompressGzip(coreio.NewBufReader(bytes.NewReader(bomb.Bytes())), coreio.NewBufWriter(&capped), 65536); err == nil {
		t.Fatal("expected zip-bomb max-output error")
	}
}

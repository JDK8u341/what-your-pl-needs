package tarx

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestUSTARRoundTripAndLongPrefix(t *testing.T) {
	var archive bytes.Buffer
	w := NewWriter(coreio.NewBufWriter(&archive))

	longPath := strings.Repeat("dir1234567/", 15) + "payload_file.bin" // 181 bytes (>100, <=255)
	payload513 := make([]byte, 513)
	for i := range payload513 {
		payload513[i] = byte(i & 0xFF)
	}

	entries := []struct {
		path string
		data []byte
	}{
		{"empty.bin", nil},
		{"exact512.bin", bytes.Repeat([]byte{'A'}, 512)},
		{longPath, payload513},
	}

	for _, e := range entries {
		if err := w.WriteHeader(&Header{
			Path:     e.path,
			Mode:     0o644,
			Size:     uint64(len(e.data)),
			MTime:    0,
			Typeflag: TypeReg,
		}); err != nil {
			t.Fatalf("WriteHeader(%s): %v", e.path, err)
		}
		if err := w.WritePayloadBytes(e.data); err != nil {
			t.Fatalf("WritePayload(%s): %v", e.path, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r := NewReader(coreio.NewBufReader(bytes.NewReader(archive.Bytes())))
	for _, want := range entries {
		hdr, err := r.NextHeader()
		if err != nil {
			t.Fatalf("NextHeader: %v", err)
		}
		if hdr.Path != want.path || hdr.Size != uint64(len(want.data)) {
			t.Fatalf("got (%q, %d), want (%q, %d)", hdr.Path, hdr.Size, want.path, len(want.data))
		}
		if _, err := VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname); err != nil {
			t.Fatalf("VerifySafePath(%q): %v", hdr.Path, err)
		}
		var out bytes.Buffer
		if err := r.ReadPayload(coreio.NewBufWriter(&out)); err != nil {
			t.Fatalf("ReadPayload: %v", err)
		}
		if !bytes.Equal(out.Bytes(), want.data) {
			t.Fatalf("payload mismatch for %s", want.path)
		}
	}
	if _, err := r.NextHeader(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestZipSlipAndSymlinkEscapeRejected(t *testing.T) {
	bad := []struct {
		path string
		tf   byte
		link string
	}{
		{"../../evil.txt", TypeReg, ""},
		{"/etc/passwd", TypeReg, ""},
		{"a/../../escape", TypeReg, ""},
		{`C:\evil.txt`, TypeReg, ""},
		{`a\b.txt`, TypeReg, ""},
		{"sub/link", TypeSymlink, "../../../etc/passwd"},
		{"sub/link", TypeSymlink, "/etc/passwd"},
		{"sub/hlink", TypeLink, "../outside"},
	}
	for _, tc := range bad {
		if _, err := VerifySafePath(tc.path, tc.tf, tc.link); err == nil {
			t.Fatalf("expected VerifySafePath(%q, %c, %q) to fail", tc.path, tc.tf, tc.link)
		}
	}

	// Internal safe symlink should pass
	if _, err := VerifySafePath("sub/link", TypeSymlink, "../ok.txt"); err != nil {
		t.Fatalf("safe internal symlink rejected: %v", err)
	}
}

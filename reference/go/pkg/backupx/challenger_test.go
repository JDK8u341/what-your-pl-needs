package backupx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
)

type tarSpecEntry struct {
	hdr     tarx.Header
	payload []byte
}

func buildTestTarGz(t *testing.T, outPath string, entries []tarSpecEntry) {
	t.Helper()
	rawTar := outPath + ".raw.tar"
	rf, err := os.Create(rawTar)
	if err != nil {
		t.Fatal(err)
	}
	rbw := coreio.NewBufWriter(rf)
	tw := tarx.NewWriter(rbw)
	for _, e := range entries {
		h := e.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("WriteHeader(%s): %v", h.Path, err)
		}
		if len(e.payload) > 0 {
			if err := tw.WritePayloadBytes(e.payload); err != nil {
				t.Fatalf("WritePayloadBytes(%s): %v", h.Path, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rbw.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = rf.Close()

	gf, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	gbw := coreio.NewBufWriter(gf)
	rf2, err := os.Open(rawTar)
	if err != nil {
		t.Fatal(err)
	}
	if err := deflatex.CompressGzip(coreio.NewBufReader(rf2), gbw, 6); err != nil {
		t.Fatal(err)
	}
	if err := gbw.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = rf2.Close()
	_ = gf.Close()
}

// Probe 2: Malicious tar archives with root-relative hardlink target escaping or symlink aliasing (tarx.TypeLink).
func TestChallengerHardlinkEscapeAndAliasingBlocked(t *testing.T) {
	tmp := t.TempDir()
	outsideFile := filepath.Join(tmp, "outside_secret.txt")
	_ = os.WriteFile(outsideFile, []byte("TOP_SECRET"), 0o644)

	cases := []struct {
		name    string
		entries []tarSpecEntry
	}{
		{
			name: "hardlink_dotdot_escape",
			entries: []tarSpecEntry{
				{hdr: tarx.Header{Path: "sub/evil", Typeflag: tarx.TypeLink, Linkname: "../outside_secret.txt", Mode: 0o644}},
			},
		},
		{
			name: "hardlink_absolute_escape",
			entries: []tarSpecEntry{
				{hdr: tarx.Header{Path: "evil", Typeflag: tarx.TypeLink, Linkname: "/etc/passwd", Mode: 0o644}},
			},
		},
		{
			name: "hardlink_nested_dotdot_escape",
			entries: []tarSpecEntry{
				{hdr: tarx.Header{Path: "a/b/evil", Typeflag: tarx.TypeLink, Linkname: "a/../../outside_secret.txt", Mode: 0o644}},
			},
		},
		{
			name: "hardlink_to_symlink_then_traverse",
			entries: []tarSpecEntry{
				{hdr: tarx.Header{Path: "sub", Typeflag: tarx.TypeDir, Mode: 0o755}},
				{hdr: tarx.Header{Path: "sym", Typeflag: tarx.TypeSymlink, Linkname: "sub", Mode: 0o777}},
				{hdr: tarx.Header{Path: "alias", Typeflag: tarx.TypeLink, Linkname: "sym", Mode: 0o777}},
				{hdr: tarx.Header{Path: "alias/pwn.txt", Typeflag: tarx.TypeReg, Size: 3, Mode: 0o644}, payload: []byte("pwn")},
			},
		},
		{
			name: "hardlink_through_symlink_parent",
			entries: []tarSpecEntry{
				{hdr: tarx.Header{Path: "sub", Typeflag: tarx.TypeDir, Mode: 0o755}},
				{hdr: tarx.Header{Path: "sub/real.txt", Typeflag: tarx.TypeReg, Size: 2, Mode: 0o644}, payload: []byte("ok")},
				{hdr: tarx.Header{Path: "sym", Typeflag: tarx.TypeSymlink, Linkname: "sub", Mode: 0o777}},
				{hdr: tarx.Header{Path: "hard_via_sym", Typeflag: tarx.TypeLink, Linkname: "sym/real.txt", Mode: 0o644}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			arc := filepath.Join(tmp, tc.name+".tar.gz")
			buildTestTarGz(t, arc, tc.entries)

			dest := filepath.Join(tmp, "dest_"+tc.name)
			if _, err := VerifyBackup(VerifyOpts{ArchivePath: arc}); err == nil {
				t.Errorf("VerifyBackup(%s) unexpectedly succeeded", tc.name)
			}
			if _, err := RestoreBackup(RestoreOpts{ArchivePath: arc, DestDir: dest}); err == nil {
				t.Errorf("RestoreBackup(%s) unexpectedly succeeded", tc.name)
			}
			if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
				t.Errorf("RestoreBackup(%s) created/touched dest %s despite failure", tc.name, dest)
			}
		})
	}
}

// Probe 2b: Valid root-relative hardlink from a subdirectory to a file in another directory must succeed.
func TestChallengerValidRootRelativeHardlink(t *testing.T) {
	tmp := t.TempDir()
	arc := filepath.Join(tmp, "valid_hardlink.tar.gz")
	buildTestTarGz(t, arc, []tarSpecEntry{
		{hdr: tarx.Header{Path: "dir1", Typeflag: tarx.TypeDir, Mode: 0o755}},
		{hdr: tarx.Header{Path: "dir1/orig.txt", Typeflag: tarx.TypeReg, Size: 5, Mode: 0o644}, payload: []byte("hello")},
		{hdr: tarx.Header{Path: "dir2", Typeflag: tarx.TypeDir, Mode: 0o755}},
		{hdr: tarx.Header{Path: "dir2/hard.txt", Typeflag: tarx.TypeLink, Linkname: "dir1/orig.txt", Mode: 0o644}},
	})
	if n, err := VerifyBackup(VerifyOpts{ArchivePath: arc}); err != nil || n != 4 {
		t.Fatalf("VerifyBackup valid hardlink failed: n=%d err=%v", n, err)
	}
	dest := filepath.Join(tmp, "dest_valid")
	if _, err := RestoreBackup(RestoreOpts{ArchivePath: arc, DestDir: dest}); err != nil {
		t.Fatalf("RestoreBackup valid hardlink failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "dir2", "hard.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("hardlink content mismatch: got=%q err=%v", string(got), err)
	}
}

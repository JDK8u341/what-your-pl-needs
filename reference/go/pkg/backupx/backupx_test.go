package backupx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
)

func TestBackupFullIncrementalEncryptedAndSymlinkGuard(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello world"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("nested content"), 0o644)
	_ = os.MkdirAll(filepath.Join(src, "empty"), 0o755)

	keyHex := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	baseArc := filepath.Join(tmp, "base.tar.gz.enc")
	baseMan := filepath.Join(tmp, "base.manifest.json")

	sum1, err := CreateBackup(BackupOpts{
		SrcDir:       src,
		OutArchive:   baseArc,
		ManifestPath: baseMan,
		Encrypt:      true,
		KeyHex:       keyHex,
	})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	// Modify, add, delete
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello modified"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "c.txt"), []byte("added file"), 0o644)
	_ = os.Remove(filepath.Join(src, "sub", "b.txt"))
	_ = os.Remove(filepath.Join(src, "sub"))

	incArc := filepath.Join(tmp, "inc.tar.gz.enc")
	incMan := filepath.Join(tmp, "inc.manifest.json")
	sum2, err := CreateIncremental(IncOpts{
		SrcDir:           src,
		BaseManifestPath: baseMan,
		OutArchive:       incArc,
		ManifestPath:     incMan,
		Encrypt:          true,
		KeyHex:           keyHex,
	})
	if err != nil {
		t.Fatalf("CreateIncremental: %v", err)
	}
	if sum2.Packed != 2 || sum2.Deleted != 1 {
		t.Fatalf("unexpected incremental summary: %+v", sum2)
	}

	if _, err := VerifyBackup(VerifyOpts{ArchivePath: incArc, ManifestPath: incMan, KeyHex: keyHex}); err != nil {
		t.Fatalf("VerifyBackup: %v", err)
	}

	dest := filepath.Join(tmp, "dest")
	rsum, err := RestoreBackup(RestoreOpts{
		ArchivePath:     incArc,
		BaseArchivePath: baseArc,
		ManifestPath:    incMan,
		DestDir:         dest,
		KeyHex:          keyHex,
	})
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if rsum.MerkleRoot != sum2.MerkleRoot || rsum.MerkleRoot == sum1.MerkleRoot {
		t.Fatalf("merkle mismatch after restore: got %s want %s", rsum.MerkleRoot, sum2.MerkleRoot)
	}

	// Tamper 1 bit in encrypted archive -> fail closed leaving new dest untouched
	tampered := filepath.Join(tmp, "tampered.tar.gz.enc")
	raw, _ := os.ReadFile(baseArc)
	raw[len(raw)-5] ^= 0x01
	_ = os.WriteFile(tampered, raw, 0o644)
	tamperDest := filepath.Join(tmp, "tamper_dest")
	if _, err := RestoreBackup(RestoreOpts{
		ArchivePath: tampered,
		DestDir:     tamperDest,
		KeyHex:      keyHex,
	}); err == nil {
		t.Fatalf("expected tamper failure")
	}
	if _, statErr := os.Stat(tamperDest); !os.IsNotExist(statErr) {
		t.Fatalf("expected tamperDest not to be created on fail-closed validation")
	}

	// Two-step symlink escape inside crafted malicious .tar.gz
	malArc := filepath.Join(tmp, "evil.tar.gz")
	tf, _ := os.Create(malArc)
	bw := coreio.NewBufWriter(tf)
	// Pipe tarx -> gzip
	rawTarPath := filepath.Join(tmp, "evil.tar")
	rf, _ := os.Create(rawTarPath)
	rbw := coreio.NewBufWriter(rf)
	tw := tarx.NewWriter(rbw)
	_ = tw.WriteHeader(&tarx.Header{Path: "escape", Typeflag: tarx.TypeSymlink, Linkname: "sub", Mode: 0o777})
	_ = tw.WriteHeader(&tarx.Header{Path: "escape/pwn.txt", Typeflag: tarx.TypeReg, Size: 3, Mode: 0o644})
	_ = tw.WritePayloadBytes([]byte("pwn"))
	_ = tw.Close()
	_ = rbw.Flush()
	_ = rf.Close()
	rf2, _ := os.Open(rawTarPath)
	_ = deflatex.CompressGzip(coreio.NewBufReader(rf2), bw, 6)
	_ = bw.Flush()
	_ = rf2.Close()
	_ = tf.Close()

	evilDest := filepath.Join(tmp, "evil_dest")
	if _, err := RestoreBackup(RestoreOpts{ArchivePath: malArc, DestDir: evilDest}); err == nil {
		t.Fatalf("expected symlink traversal error")
	}
	if _, statErr := os.Stat(evilDest); !os.IsNotExist(statErr) {
		t.Fatalf("expected evilDest untouched on rejected archive")
	}
}

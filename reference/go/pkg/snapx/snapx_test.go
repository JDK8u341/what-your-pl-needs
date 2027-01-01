package snapx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotCreateDiffVerifyAndRename(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "old"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "empty"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "old", "a.txt"), []byte("hello-rename"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "mod.txt"), []byte("v1"), 0o644)

	s1, err := CreateSnapshot(dir, SnapOptions{})
	if err != nil {
		t.Fatalf("CreateSnapshot s1: %v", err)
	}
	s1b, err := CreateSnapshot(dir, SnapOptions{})
	if err != nil {
		t.Fatalf("CreateSnapshot s1b: %v", err)
	}
	if s1.MerkleRoot != s1b.MerkleRoot {
		t.Fatalf("merkle root not deterministic: %s != %s", s1.MerkleRoot, s1b.MerkleRoot)
	}

	// Verify passes
	vr, err := VerifySnapshot(dir, s1)
	if err != nil || !vr.OK {
		t.Fatalf("VerifySnapshot failed: vr=%+v err=%v", vr, err)
	}

	// Rename old/a.txt -> new/b.txt, modify mod.txt, add added.txt
	_ = os.MkdirAll(filepath.Join(dir, "new"), 0o755)
	_ = os.Rename(filepath.Join(dir, "old", "a.txt"), filepath.Join(dir, "new", "b.txt"))
	_ = os.Remove(filepath.Join(dir, "old"))
	_ = os.WriteFile(filepath.Join(dir, "mod.txt"), []byte("v2"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "added.txt"), []byte("extra"), 0o644)

	s2, err := CreateSnapshot(dir, SnapOptions{Base: &s1})
	if err != nil {
		t.Fatalf("CreateSnapshot s2: %v", err)
	}
	diff := DiffSnapshots(s1, s2)
	if len(diff.Renamed) != 1 || diff.Renamed[0].From != "old/a.txt" || diff.Renamed[0].To != "new/b.txt" {
		t.Fatalf("expected rename old/a.txt -> new/b.txt, got %+v", diff.Renamed)
	}
	if len(diff.Modified) != 1 || diff.Modified[0] != "mod.txt" {
		t.Fatalf("expected modified=[mod.txt], got %+v", diff.Modified)
	}
	if len(diff.Added) != 1 || diff.Added[0] != "added.txt" {
		t.Fatalf("expected added=[added.txt], got %+v", diff.Added)
	}

	// Verify fails against old snapshot
	vrFail, err := VerifySnapshot(dir, s1)
	if err != nil || vrFail.OK {
		t.Fatalf("expected verify fail against s1, got %+v err=%v", vrFail, err)
	}
}

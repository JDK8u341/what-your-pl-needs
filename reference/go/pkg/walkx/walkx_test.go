package walkx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
)

func TestWalkSortFilterGitignoreAndDeep(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.log\n!keep.log\nbuild/\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "build"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "build", "x.o"), []byte("obj"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "sub", ".gitignore"), []byte("*.tmp\n!drop.log\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "a.go"), []byte("package sub\n// needle\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "b.tmp"), []byte("tmp"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "drop.log"), []byte("ok"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "other.log"), []byte("skip"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "keep.log"), []byte("keep"), 0o644)

	res, err := Walk(dir, WalkOptions{MaxDepth: -1})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	var got []string
	for _, e := range res.Entries {
		got = append(got, e.RelPath)
	}
	want := []string{"keep.log", "sub", "sub/a.go", "sub/drop.log"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}

	re, _ := regexx.Compile("needle", false)
	grepRes, err := Walk(dir, WalkOptions{MaxDepth: -1, Grep: re})
	if err != nil {
		t.Fatalf("Walk grep: %v", err)
	}
	if len(grepRes.Entries) != 1 || grepRes.Entries[0].RelPath != "sub/a.go" {
		t.Fatalf("grep got %+v", grepRes.Entries)
	}

	// 120-deep chain
	deep := filepath.Join(dir, "deep")
	cur := deep
	for i := 0; i < 120; i++ {
		cur = filepath.Join(cur, "d")
	}
	if err := os.MkdirAll(cur, 0o755); err != nil {
		t.Fatalf("MkdirAll 120: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cur, "leaf.txt"), []byte("leaf"), 0o644); err != nil {
		t.Fatalf("WriteFile leaf: %v", err)
	}
	deepRes, err := Walk(deep, WalkOptions{MaxDepth: -1, Types: []EntryKind{KindFile}})
	if err != nil {
		t.Fatalf("Walk deep: %v", err)
	}
	if len(deepRes.Entries) != 1 {
		t.Fatalf("deep entries = %d, want 1", len(deepRes.Entries))
	}
}

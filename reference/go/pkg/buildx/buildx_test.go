package buildx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCycleDetectionBeforeSpawn(t *testing.T) {
	dir := t.TempDir()
	tomlSrc := `
[targets.a]
deps = ["b"]
cmd = ["echo", "a"]

[targets.b]
deps = ["c"]
cmd = ["echo", "b"]

[targets.c]
deps = ["a"]
cmd = ["echo", "c"]
`
	mPath := filepath.Join(dir, "build.toml")
	if err := os.WriteFile(mPath, []byte(tomlSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	var errBuf bytes.Buffer
	rep, err := ExecuteBuild(m, nil, BuildOpts{ErrLog: &errBuf})
	if err == nil || rep.OK {
		t.Fatalf("expected cycle error, got rep=%+v err=%v", rep, err)
	}
	if len(rep.Executed) != 0 {
		t.Fatalf("expected 0 executed on cycle, got %v", rep.Executed)
	}
	if !bytes.Contains(errBuf.Bytes(), []byte("MB001")) {
		t.Fatalf("expected diagx MB001 in stderr, got %q", errBuf.String())
	}
}

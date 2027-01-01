package hermesx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildTestTool(t *testing.T, dir string) string {
	t.Helper()
	toolSrc := filepath.Join(dir, "tool.go")
	code := `package main
import (
	"os"
	"strings"
)
func main() {
	op := os.Args[1]
	if op == "strip" {
		b, err := os.ReadFile(os.Args[2])
		if err != nil { os.Exit(1) }
		var out []string
		for _, l := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "#") {
				out = append(out, l)
			}
		}
		_ = os.MkdirAll("out", 0755)
		_ = os.WriteFile(os.Args[3], []byte(strings.Join(out, "\n")), 0644)
		return
	}
	if op == "copy" {
		b, err := os.ReadFile(os.Args[2])
		if err != nil { os.Exit(1) }
		_ = os.MkdirAll("out", 0755)
		_ = os.WriteFile(os.Args[3], append([]byte("["+os.Args[4]+"]"), b...), 0644)
		return
	}
	if op == "escape" {
		if _, err := os.ReadFile(os.Args[2]); err != nil {
			os.Exit(1)
		}
	}
}
`
	_ = os.WriteFile(toolSrc, []byte(code), 0o644)
	exe := filepath.Join(dir, "htool")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", exe, toolSrc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("buildTestTool: %v\n%s", err, out)
	}
	return exe
}

func TestHermeticBuildEarlyCutoffAndSandbox(t *testing.T) {
	dir := t.TempDir()
	toolExe := buildTestTool(t, dir)
	toolArg := filepath.ToSlash(toolExe)
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src", "a.txt"), []byte("# comment 1\nhello=world\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("top-secret"), 0o644)

	var sb strings.Builder
	sb.WriteString("[build]\ncache_dir = \".hermes-cache\"\n\n")
	sb.WriteString(fmt.Sprintf("[[target]]\nname = \"t0\"\ninputs = [\"src/a.txt\"]\ndeps = []\noutputs = [\"out/t0.ir\"]\ncmd = [%q, \"strip\", \"src/a.txt\", \"out/t0.ir\"]\n\n", toolArg))
	for i := 1; i <= 5; i++ {
		sb.WriteString(fmt.Sprintf("[[target]]\nname = \"t%d\"\ninputs = []\ndeps = [\"t0\"]\noutputs = [\"out/t%d.o\"]\ncmd = [%q, \"copy\", \"out/t0.ir\", \"out/t%d.o\", \"t%d\"]\n\n", i, i, toolArg, i, i))
	}
	manifest := filepath.Join(dir, "hermes.toml")
	_ = os.WriteFile(manifest, []byte(sb.String()), 0o644)

	tracePath := filepath.Join(dir, "trace.json")
	st1, err := RunHermeticBuild(BuildOpts{ManifestPath: manifest, WorkDir: dir, Jobs: 4, TracePath: tracePath})
	if err != nil {
		t.Fatalf("cold build: %v", err)
	}
	if st1.ExecutedActions != 6 || st1.TotalTargets != 6 {
		t.Fatalf("cold stats = %+v", st1)
	}

	// Rebuild noop
	st2, err := RunHermeticBuild(BuildOpts{ManifestPath: manifest, WorkDir: dir, Jobs: 4})
	if err != nil || st2.ExecutedActions != 0 || st2.LocalCacheHits != 6 {
		t.Fatalf("noop rebuild stats = %+v err=%v", st2, err)
	}

	// Edit comment in src/a.txt -> t0 re-runs, produces same out/t0.ir -> 5 early cutoffs!
	_ = os.WriteFile(filepath.Join(dir, "src", "a.txt"), []byte("# different comment 2\nhello=world\n"), 0o644)
	st3, err := RunHermeticBuild(BuildOpts{ManifestPath: manifest, WorkDir: dir, Jobs: 4})
	if err != nil {
		t.Fatalf("early cutoff build: %v", err)
	}
	if st3.ExecutedActions != 1 || st3.EarlyCutoffs != 5 || st3.LocalCacheHits != 5 {
		t.Fatalf("expected 1 exec + 5 early cutoffs, got %+v", st3)
	}

	// Undeclared file read inside sandbox must fail!
	escManifest := filepath.Join(dir, "escape.toml")
	_ = os.WriteFile(escManifest, []byte(fmt.Sprintf("[[target]]\nname = \"esc\"\ninputs = []\ndeps = []\noutputs = [\"out/x\"]\ncmd = [%q, \"escape\", \"secret.txt\"]\n", toolArg)), 0o644)
	if _, err := RunHermeticBuild(BuildOpts{ManifestPath: escManifest, WorkDir: dir, Jobs: 1}); err == nil {
		t.Fatal("expected hermetic sandbox to block reading undeclared secret.txt")
	}
}

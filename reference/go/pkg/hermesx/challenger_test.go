package hermesx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
)

func buildChallengerTool(t *testing.T, dir string) string {
	t.Helper()
	toolSrc := filepath.Join(dir, "ctool.go")
	code := `package main
import (
	"os"
	"strings"
)
func main() {
	op := os.Args[1]
	switch op {
	case "strip":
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
	case "copy":
		b, err := os.ReadFile(os.Args[2])
		if err != nil { os.Exit(1) }
		_ = os.MkdirAll("out", 0755)
		_ = os.WriteFile(os.Args[3], append([]byte("["+os.Args[4]+"]"), b...), 0644)
	case "readhost":
		if _, err := os.ReadFile(os.Args[2]); err != nil {
			os.Exit(1)
		}
		_ = os.MkdirAll("out", 0755)
		_ = os.WriteFile(os.Args[3], []byte("leaked"), 0644)
	}
}
`
	_ = os.WriteFile(toolSrc, []byte(code), 0o644)
	exe := filepath.Join(dir, "ctool")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", exe, toolSrc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("buildChallengerTool: %v\n%s", err, out)
	}
	return exe
}

func TestChallengerHermesRestorePathTraversalRejected(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	blobs := filepath.Join(base, "blobs")
	_ = os.MkdirAll(ws, 0o755)
	_ = os.MkdirAll(blobs, 0o755)

	payload := []byte("pwned")
	sum := cryptox.SHA256Sum(payload)
	sha := binx.HexEncodeLower(sum[:])
	_ = os.WriteFile(filepath.Join(blobs, sha), payload, 0o644)

	escapePath := filepath.Join(base, "escape.txt")
	maliciousAction := fmt.Sprintf(`{"outputs":[{"path":"../escape.txt","sha256":%q}]}`, sha)
	if _, ok := restoreFromActionJSON([]byte(maliciousAction), blobs, ws); ok {
		t.Fatal("restoreFromActionJSON accepted path traversal ../escape.txt")
	}
	if _, err := os.Stat(escapePath); err == nil {
		t.Fatalf("path traversal created file outside workspace at %s", escapePath)
	}
}

func TestChallengerHermesSandboxAnd30LayerEarlyCutoff(t *testing.T) {
	dir := t.TempDir()
	toolExe := buildChallengerTool(t, dir)
	toolArg := filepath.ToSlash(toolExe)
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src", "root.txt"), []byte("# initial comment\nbody=1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "undeclared_host.txt"), []byte("secret"), 0o644)

	// 1. 32-target 3-layer DAG: t0 -> l1_0..l1_9 -> l2_0..l2_9 -> l3_0..l3_9 (31 downstream)
	var sb strings.Builder
	sb.WriteString("[build]\ncache_dir = \".hermes-cache\"\n\n")
	sb.WriteString(fmt.Sprintf("[[target]]\nname = \"t0\"\ninputs = [\"src/root.txt\"]\ndeps = []\noutputs = [\"out/t0.ir\"]\ncmd = [%q, \"strip\", \"src/root.txt\", \"out/t0.ir\"]\n\n", toolArg))
	for i := 0; i < 10; i++ {
		sb.WriteString(fmt.Sprintf("[[target]]\nname = \"l1_%d\"\ninputs = []\ndeps = [\"t0\"]\noutputs = [\"out/l1_%d.o\"]\ncmd = [%q, \"copy\", \"out/t0.ir\", \"out/l1_%d.o\", \"l1_%d\"]\n\n", i, i, toolArg, i, i))
		sb.WriteString(fmt.Sprintf("[[target]]\nname = \"l2_%d\"\ninputs = []\ndeps = [\"l1_%d\"]\noutputs = [\"out/l2_%d.o\"]\ncmd = [%q, \"copy\", \"out/l1_%d.o\", \"out/l2_%d.o\", \"l2_%d\"]\n\n", i, i, i, toolArg, i, i, i))
		sb.WriteString(fmt.Sprintf("[[target]]\nname = \"l3_%d\"\ninputs = []\ndeps = [\"l2_%d\"]\noutputs = [\"out/l3_%d.o\"]\ncmd = [%q, \"copy\", \"out/l2_%d.o\", \"out/l3_%d.o\", \"l3_%d\"]\n\n", i, i, i, toolArg, i, i, i))
	}
	manifest := filepath.Join(dir, "hermes.toml")
	_ = os.WriteFile(manifest, []byte(sb.String()), 0o644)

	st1, err := RunHermeticBuild(BuildOpts{ManifestPath: manifest, WorkDir: dir, Jobs: 4})
	if err != nil || st1.ExecutedActions != 31 {
		t.Fatalf("cold 31-target build: stats=%+v err=%v", st1, err)
	}

	// Comment-only change in src/root.txt -> t0 re-runs, all 30 downstream targets hit early cutoff!
	_ = os.WriteFile(filepath.Join(dir, "src", "root.txt"), []byte("# edited comment only\nbody=1\n"), 0o644)
	st2, err := RunHermeticBuild(BuildOpts{ManifestPath: manifest, WorkDir: dir, Jobs: 4})
	if err != nil {
		t.Fatalf("early cutoff build failed: %v", err)
	}
	if st2.ExecutedActions != 1 || st2.EarlyCutoffs != 30 || st2.LocalCacheHits != 30 {
		t.Fatalf("expected 1 executed + 30 early cutoffs, got %+v", st2)
	}

	// 2. Undeclared host-file access propagation (both relative and ../ traversal)
	for _, badTarget := range []string{"undeclared_host.txt", "../undeclared_host.txt", "../../undeclared_host.txt"} {
		escManifest := filepath.Join(dir, "esc.toml")
		_ = os.WriteFile(escManifest, []byte(fmt.Sprintf("[[target]]\nname = \"esc\"\ninputs = []\ndeps = []\noutputs = [\"out/x\"]\ncmd = [%q, \"readhost\", %q, \"out/x\"]\n\n[[target]]\nname = \"down\"\ninputs = []\ndeps = [\"esc\"]\noutputs = [\"out/y\"]\ncmd = [%q, \"copy\", \"out/x\", \"out/y\", \"d\"]\n", toolArg, badTarget, toolArg)), 0o644)
		if _, err := RunHermeticBuild(BuildOpts{ManifestPath: escManifest, WorkDir: dir, Jobs: 2}); err == nil {
			t.Fatalf("expected undeclared host-file access %q to fail hermetic build", badTarget)
		}
		if _, err := os.Stat(filepath.Join(dir, "out", "y")); err == nil {
			t.Fatalf("downstream target ran despite upstream undeclared access failure")
		}
	}
}

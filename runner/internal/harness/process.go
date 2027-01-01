package harness

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

// ProcessSpec describes a single child process execution.
type ProcessSpec struct {
	Argv           []string
	CommandBaseDir string            // Base directory for resolving relative executable paths in Argv[0]
	WorkDir        string            // Working directory for the child process
	Env            map[string]string // Overlaid onto inherited os.Environ() (no PATH stripping!)
	UnsetEnv       []string          // Specific keys removed for deterministic env tests (e.g. #03)
	Stdin          []byte
	StdinGen       func(w io.Writer) error
	StdoutConsumer func(r io.Reader) error
	Timeout        time.Duration
}

// ProcessResult holds the observed outputs, exit status, duration, and peak RSS of a child process.
type ProcessResult struct {
	ExitCode             int
	Stdout               []byte
	Stderr               []byte
	Duration             time.Duration
	PeakRSSBytes         uint64
	PreExecRSSBoundBytes uint64 // Linux: proven upper bound for the launcher address space
	TimedOut             bool
	StartErr             error
	StdoutErr            error
	StdinWriteErr        error
}

// resolveExecutable locates argv0 without stripping PATH, resolving relative paths containing
// a path separator against baseDir so fs-sandbox temp dirs do not break relative run_cmd paths.
func resolveExecutable(argv0, baseDir string) (string, error) {
	if argv0 == "" {
		return "", fmt.Errorf("empty command")
	}
	candidate := argv0
	if !filepath.IsAbs(candidate) && (strings.ContainsRune(candidate, '/') || strings.ContainsRune(candidate, '\\')) && baseDir != "" {
		candidate = filepath.Join(baseDir, candidate)
	}
	resolved, err := exec.LookPath(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve executable %q: %w", argv0, err)
	}
	abs, err := filepath.Abs(resolved)
	if err == nil {
		return abs, nil
	}
	return resolved, nil
}

// buildEnvList starts from the full inherited environment (respecting the honor-system rule:
// never strip PATH or host toolchain variables), applies config/case overrides,
// then removes explicitly unset keys so a profile cannot invalidate a test fixture.
func buildEnvList(overrides map[string]string, unset []string) []string {
	caseInsensitive := runtime.GOOS == "windows"
	normKey := func(k string) string {
		if caseInsensitive {
			return strings.ToUpper(k)
		}
		return k
	}

	type kv struct {
		key string
		val string
	}
	envMap := make(map[string]kv)
	for _, entry := range os.Environ() {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := entry[:idx]
		v := entry[idx+1:]
		envMap[normKey(k)] = kv{key: k, val: v}
	}
	for k, v := range overrides {
		envMap[normKey(k)] = kv{key: k, val: v}
	}
	for _, k := range unset {
		delete(envMap, normKey(k))
	}

	keys := make([]string, 0, len(envMap))
	for nk := range envMap {
		keys = append(keys, nk)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, nk := range keys {
		item := envMap[nk]
		out = append(out, item.key+"="+item.val)
	}
	return out
}

// prepareSandbox creates an isolated temporary directory and populates any fixture files and setup hook.
func prepareSandbox(fixtures []suites.FixtureFile, setupFn func(dir string) error) (string, func(), error) {
	dir, err := os.MkdirTemp("", "wypn-sandbox-*")
	if err != nil {
		return "", nil, fmt.Errorf("create sandbox temp dir: %w", err)
	}
	cleanup := func() {
		_ = os.RemoveAll(dir)
	}

	for _, f := range fixtures {
		cleanRel := filepath.Clean(filepath.FromSlash(f.RelPath))
		if filepath.IsAbs(cleanRel) || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
			cleanup()
			return "", nil, fmt.Errorf("fixture path %q escapes sandbox", f.RelPath)
		}
		dst := filepath.Join(dir, cleanRel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("mkdir for fixture %q: %w", f.RelPath, err)
		}
		mode := f.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(dst, f.Content, mode); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("write fixture %q: %w", f.RelPath, err)
		}
	}

	if setupFn != nil {
		if err := setupFn(dir); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("sandbox setup hook: %w", err)
		}
	}

	return dir, cleanup, nil
}

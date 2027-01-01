package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	RegisterStage8()
}

// RegisterStage8 registers Stage 8 challenges (#71-#80) into the global registry.
func RegisterStage8() {
	Register(s71BPTreeStore())
	Register(s72LSMStore())
	Register(s73BM25Search())
	Register(s74ColumnarTS())
	Register(s75MiniSQL())
	Register(s76MVCCAries())
	Register(s77StreamWindow())
	Register(s78GitPack())
	Register(s79ArtifactReg())
	Register(s80PropGraph())
}

func s8Remaining(ctx CustomRunContext, fallback time.Duration) time.Duration {
	return s7CtxRemaining(ctx, fallback)
}

func s8RunCLI(ctx CustomRunContext, workDir string, stdin []byte, timeout time.Duration, args ...string) SubprocessOutcome {
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return SubprocessOutcome{ExitCode: -1, StartErr: ctx.Ctx.Err(), TimedOut: true}
	}
	argv := append(append([]string{}, ctx.BaseCmd...), args...)
	if workDir == "" {
		workDir = ctx.WorkDir
	}
	return ctx.RunProcess(argv, workDir, ctx.Env, stdin, s8Remaining(ctx, timeout))
}

func s8StartProc(ctx CustomRunContext, workDir string, timeout time.Duration, args ...string) (ManagedProc, error) {
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return nil, ctx.Ctx.Err()
	}
	argv := append(append([]string{}, ctx.BaseCmd...), args...)
	if workDir == "" {
		workDir = ctx.WorkDir
	}
	return ctx.StartManaged(ManagedProcSpec{
		Argv:           argv,
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        workDir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Timeout:        s8Remaining(ctx, timeout),
	})
}

func s8MakeDir(ctx CustomRunContext, name string) (string, func(), error) {
	base := ctx.WorkDir
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "wypn-s8-"+name+"-*")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func s8ParseJSONObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(data)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode JSON object (%q): %w", strings.TrimSpace(string(data)), err)
	}
	return m, nil
}

func s8Fail(msg string, inv int, peak uint64, dur time.Duration, out SubprocessOutcome) CustomRunResult {
	return CustomRunResult{
		Passed:          false,
		Message:         msg,
		ExitCode:        out.ExitCode,
		TimedOut:        out.TimedOut,
		Duration:        dur,
		PeakRSSBytes:    s7MaxU64(peak, out.PeakRSSBytes),
		InvocationCount: inv,
		ActualBytes:     out.Stdout,
		Stderr:          out.Stderr,
	}
}

func s8ToFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}

func s8CountDirFiles(dir string) int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cnt := 0
	for _, e := range ents {
		if !e.IsDir() {
			cnt++
		}
	}
	return cnt
}

func s8WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestParseValidConfig(t *testing.T) {
	tomlData := `
# Sample wypn.toml
[language]
name = "Go-Ref"
version = "1.27.0"
paradigm = "imperative"
host_runtime = "native"

[lifecycle]
# Multi-line array with comments and literal string
build_cmd = [
    "go",
    "build", # inline comment
    "-o",
    '{build_dir}/{id}-{slug}{exe}',
    "./cmd/{id}-{slug}",
]
run_cmd = ["{build_dir}/{id}-{slug}{exe}"]
build_dir = "out/bin"
calibrate_cmd = ["{build_dir}/01-mininl{exe}"]
calibrate_stdin = ""
workdir = "subproj"
build_timeout_sec = 90

[env]
GOFLAGS = "-trimpath"
`

	base := filepath.Join(t.TempDir(), "repo")
	cfg, err := Parse([]byte(tomlData), base)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if cfg.Language.Name != "Go-Ref" || cfg.Language.Version != "1.27.0" ||
		cfg.Language.Paradigm != "imperative" || cfg.Language.HostRuntime != "native" {
		t.Fatalf("unexpected language config: %+v", cfg.Language)
	}

	wantBuild := []string{"go", "build", "-o", "{build_dir}/{id}-{slug}{exe}", "./cmd/{id}-{slug}"}
	if !reflect.DeepEqual(cfg.Lifecycle.BuildCmd, wantBuild) {
		t.Fatalf("BuildCmd = %v, want %v", cfg.Lifecycle.BuildCmd, wantBuild)
	}
	wantRun := []string{"{build_dir}/{id}-{slug}{exe}"}
	if !reflect.DeepEqual(cfg.Lifecycle.RunCmd, wantRun) {
		t.Fatalf("RunCmd = %v, want %v", cfg.Lifecycle.RunCmd, wantRun)
	}
	if cfg.Lifecycle.BuildTimeoutSec != 90 {
		t.Fatalf("BuildTimeoutSec = %d, want 90", cfg.Lifecycle.BuildTimeoutSec)
	}
	if cfg.Env["GOFLAGS"] != "-trimpath" {
		t.Fatalf("Env[GOFLAGS] = %q, want -trimpath", cfg.Env["GOFLAGS"])
	}

	wantWD := filepath.Join(base, "subproj")
	if cfg.ResolvedWorkDir() != wantWD {
		t.Fatalf("ResolvedWorkDir = %q, want %q", cfg.ResolvedWorkDir(), wantWD)
	}
	wantBD := filepath.Join(wantWD, "out", "bin")
	if cfg.ResolvedBuildDir() != wantBD {
		t.Fatalf("ResolvedBuildDir = %q, want %q", cfg.ResolvedBuildDir(), wantBD)
	}

	vars := cfg.VarsFor(1, "mininl")
	if vars.ID != "01" || vars.Slug != "mininl" || vars.BuildDir != wantBD {
		t.Fatalf("unexpected vars: %+v", vars)
	}
	expanded := ExpandCommand(cfg.Lifecycle.BuildCmd, vars)
	wantExe := ""
	if runtime.GOOS == "windows" {
		wantExe = ".exe"
	}
	wantOutArg := wantBD + "/01-mininl" + wantExe
	if expanded[3] != wantOutArg {
		t.Fatalf("expanded[3] = %q, want %q", expanded[3], wantOutArg)
	}
	if expanded[4] != "./cmd/01-mininl" {
		t.Fatalf("expanded[4] = %q, want ./cmd/01-mininl", expanded[4])
	}
}

func TestParseDefaultsAndEscapes(t *testing.T) {
	tomlData := "\uFEFF" + `
[language]
name = "Esc\"Test\t\u0041"

[lifecycle]
run_cmd = ["python", "-u", 'C:\raw\path\{id}.py']
`
	base := t.TempDir()
	cfg, err := Parse([]byte(tomlData), base)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if cfg.Language.Name != "Esc\"Test\tA" {
		t.Fatalf("Language.Name = %q", cfg.Language.Name)
	}
	if cfg.Lifecycle.BuildDir != DefaultBuildDir {
		t.Fatalf("BuildDir = %q, want %q", cfg.Lifecycle.BuildDir, DefaultBuildDir)
	}
	if cfg.Lifecycle.RunCmd[2] != `C:\raw\path\{id}.py` {
		t.Fatalf("literal string mangled: %q", cfg.Lifecycle.RunCmd[2])
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "missing lifecycle",
			src:  "[language]\nname = \"x\"\n",
			want: "missing required [lifecycle]",
		},
		{
			name: "empty run_cmd",
			src:  "[lifecycle]\nrun_cmd = []\n",
			want: "non-empty",
		},
		{
			name: "bad type",
			src:  "[lifecycle]\nrun_cmd = \"not-an-array\"\n",
			want: "must be an array",
		},
		{
			name: "duplicate key",
			src:  "[lifecycle]\nrun_cmd = [\"a\"]\nrun_cmd = [\"b\"]\n",
			want: "duplicate key",
		},
		{
			name: "unknown lifecycle key",
			src:  "[lifecycle]\nrun_cmd = [\"a\"]\nunknown_key = \"x\"\n",
			want: "unknown key",
		},
		{
			name: "unterminated string",
			src:  "[lifecycle]\nrun_cmd = [\"unterminated]\n",
			want: "unterminated",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src), t.TempDir())
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wypn.toml")
	content := "[language]\nname = \"TestPL\"\n[lifecycle]\nrun_cmd = [\"echo\", \"{id}\"]\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile failed: %v", err)
	}
	if cfg.SourcePath != path {
		t.Fatalf("SourcePath = %q, want %q", cfg.SourcePath, path)
	}
	if cfg.ResolvedWorkDir() != dir {
		t.Fatalf("ResolvedWorkDir = %q, want %q", cfg.ResolvedWorkDir(), dir)
	}
}

func TestQuotedDottedEnvKeys(t *testing.T) {
	cfg, err := Parse([]byte("env.'one.dot' = 'first'\n[lifecycle]\nrun_cmd=['tool']\n[env]\n\"two.dots.here\" = 'second'\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"one.dot": "first", "two.dots.here": "second"}
	if !reflect.DeepEqual(cfg.Env, want) {
		t.Fatalf("env = %#v, want %#v", cfg.Env, want)
	}
}

func TestBuildTimeoutMustFitDuration(t *testing.T) {
	// This is the first integral seconds value whose nanosecond conversion
	// overflows time.Duration. A negative timeout disables enforcement.
	_, err := Parse([]byte("[lifecycle]\nrun_cmd=['tool']\nbuild_timeout_sec=9223372037\n"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "build_timeout_sec") {
		t.Fatalf("expected useful timeout error, got %v", err)
	}
}

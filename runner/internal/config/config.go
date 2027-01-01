package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DefaultBuildDir        = ".wypn-build"
	DefaultBuildTimeoutSec = 120
)

// Config represents a parsed wypn.toml configuration file.
type Config struct {
	Language  LanguageConfig
	Lifecycle LifecycleConfig
	Env       map[string]string

	// SourcePath is the path to the loaded wypn.toml (if loaded from disk).
	SourcePath string
	// BaseDir is the directory containing wypn.toml (used to resolve relative workdir/build_dir).
	BaseDir string
}

// LanguageConfig holds descriptive metadata about the language under test.
// Used solely for reporting; never changes correctness gates.
type LanguageConfig struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Paradigm    string `json:"paradigm"`
	HostRuntime string `json:"host_runtime"`
}

// LifecycleConfig describes how to build, run, and calibrate challenge binaries.
type LifecycleConfig struct {
	BuildCmd        []string `json:"build_cmd,omitempty"`
	RunCmd          []string `json:"run_cmd"`
	BuildDir        string   `json:"build_dir"`
	CalibrateCmd    []string `json:"calibrate_cmd,omitempty"`
	CalibrateStdin  string   `json:"calibrate_stdin,omitempty"`
	WorkDir         string   `json:"workdir,omitempty"`
	BuildTimeoutSec int      `json:"build_timeout_sec,omitempty"`
}

// TemplateVars supplies placeholder values for build_cmd / run_cmd / calibrate_cmd expansion.
type TemplateVars struct {
	ID       string // Zero-padded 2-digit ID, e.g. "01"
	Slug     string // Challenge slug, e.g. "mininl"
	BuildDir string // Resolved build directory path
	WorkDir  string // Resolved working directory path
	Exe      string // ".exe" on Windows, "" on Unix
}

// LoadFile reads and parses a wypn.toml file from disk.
func LoadFile(path string) (*Config, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path %q: %w", path, err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", absPath, err)
	}
	cfg, err := Parse(data, filepath.Dir(absPath))
	if err != nil {
		return nil, fmt.Errorf("parse %q: %w", absPath, err)
	}
	cfg.SourcePath = absPath
	return cfg, nil
}

// Parse parses wypn.toml bytes using baseDir as the anchor for relative paths.
func Parse(data []byte, baseDir string) (*Config, error) {
	doc, err := parseTOML(string(data))
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Lifecycle: LifecycleConfig{
			BuildDir:        DefaultBuildDir,
			BuildTimeoutSec: DefaultBuildTimeoutSec,
		},
		Env:     make(map[string]string),
		BaseDir: baseDir,
	}

	if lang, ok := doc["language"]; ok {
		for k, v := range lang {
			s, err := asString(v, "language."+k)
			if err != nil {
				return nil, err
			}
			switch k {
			case "name":
				cfg.Language.Name = s
			case "version":
				cfg.Language.Version = s
			case "paradigm":
				cfg.Language.Paradigm = s
			case "host_runtime":
				cfg.Language.HostRuntime = s
			default:
				return nil, fmt.Errorf("unknown key language.%s", k)
			}
		}
	}

	lc, ok := doc["lifecycle"]
	if !ok {
		return nil, fmt.Errorf("missing required [lifecycle] section")
	}
	for k, v := range lc {
		switch k {
		case "build_cmd":
			arr, err := asStringSlice(v, "lifecycle.build_cmd")
			if err != nil {
				return nil, err
			}
			cfg.Lifecycle.BuildCmd = arr
		case "run_cmd":
			arr, err := asStringSlice(v, "lifecycle.run_cmd")
			if err != nil {
				return nil, err
			}
			cfg.Lifecycle.RunCmd = arr
		case "build_dir":
			s, err := asString(v, "lifecycle.build_dir")
			if err != nil {
				return nil, err
			}
			if s != "" {
				cfg.Lifecycle.BuildDir = s
			}
		case "calibrate_cmd":
			arr, err := asStringSlice(v, "lifecycle.calibrate_cmd")
			if err != nil {
				return nil, err
			}
			cfg.Lifecycle.CalibrateCmd = arr
		case "calibrate_stdin":
			s, err := asString(v, "lifecycle.calibrate_stdin")
			if err != nil {
				return nil, err
			}
			cfg.Lifecycle.CalibrateStdin = s
		case "workdir":
			s, err := asString(v, "lifecycle.workdir")
			if err != nil {
				return nil, err
			}
			cfg.Lifecycle.WorkDir = s
		case "build_timeout_sec":
			n, err := asInt(v, "lifecycle.build_timeout_sec")
			if err != nil {
				return nil, err
			}
			if n <= 0 {
				return nil, fmt.Errorf("lifecycle.build_timeout_sec must be > 0, got %d", n)
			}
			if int64(int(n)) != n || n > math.MaxInt64/int64(time.Second) {
				return nil, fmt.Errorf("lifecycle.build_timeout_sec is too large: %d", n)
			}
			cfg.Lifecycle.BuildTimeoutSec = int(n)
		default:
			return nil, fmt.Errorf("unknown key lifecycle.%s", k)
		}
	}

	if envSec, ok := doc["env"]; ok {
		for k, v := range envSec {
			s, err := asString(v, "env."+k)
			if err != nil {
				return nil, err
			}
			cfg.Env[k] = s
		}
	}

	if len(cfg.Lifecycle.RunCmd) == 0 {
		return nil, fmt.Errorf("lifecycle.run_cmd must be a non-empty string array")
	}
	if cfg.Language.Name == "" {
		cfg.Language.Name = "unknown"
	}

	return cfg, nil
}

// ResolvedWorkDir returns the absolute working directory used for build and default execution.
func (c *Config) ResolvedWorkDir() string {
	base := c.BaseDir
	if base == "" {
		if wd, err := os.Getwd(); err == nil {
			base = wd
		}
	}
	if c.Lifecycle.WorkDir == "" {
		return base
	}
	if filepath.IsAbs(c.Lifecycle.WorkDir) {
		return filepath.Clean(c.Lifecycle.WorkDir)
	}
	return filepath.Clean(filepath.Join(base, c.Lifecycle.WorkDir))
}

// ResolvedBuildDir returns the absolute path to the build output directory.
func (c *Config) ResolvedBuildDir() string {
	bd := c.Lifecycle.BuildDir
	if bd == "" {
		bd = DefaultBuildDir
	}
	if filepath.IsAbs(bd) {
		return filepath.Clean(bd)
	}
	return filepath.Clean(filepath.Join(c.ResolvedWorkDir(), bd))
}

// BuildTimeout returns the timeout duration for challenge build steps.
func (c *Config) BuildTimeout() time.Duration {
	sec := c.Lifecycle.BuildTimeoutSec
	if sec <= 0 {
		sec = DefaultBuildTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

// VarsFor constructs TemplateVars for a challenge ID and slug.
func (c *Config) VarsFor(id int, slug string) TemplateVars {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	return TemplateVars{
		ID:       fmt.Sprintf("%02d", id),
		Slug:     slug,
		BuildDir: c.ResolvedBuildDir(),
		WorkDir:  c.ResolvedWorkDir(),
		Exe:      exe,
	}
}

// ExpandCommand replaces {id}, {slug}, {build_dir}, {workdir}, and {exe} in each command token.
func ExpandCommand(cmd []string, vars TemplateVars) []string {
	if len(cmd) == 0 {
		return nil
	}
	r := strings.NewReplacer(
		"{id}", vars.ID,
		"{slug}", vars.Slug,
		"{build_dir}", vars.BuildDir,
		"{workdir}", vars.WorkDir,
		"{exe}", vars.Exe,
	)
	out := make([]string, len(cmd))
	for i, tok := range cmd {
		out[i] = r.Replace(tok)
	}
	return out
}

func asString(v any, field string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string, got %T", field, v)
	}
	return s, nil
}

func asInt(v any, field string) (int64, error) {
	n, ok := v.(int64)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer, got %T", field, v)
	}
	return n, nil
}

func asStringSlice(v any, field string) ([]string, error) {
	raw, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings, got %T", field, v)
	}
	out := make([]string, len(raw))
	for i, item := range raw {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d] must be a string, got %T", field, i, item)
		}
		out[i] = s
	}
	return out, nil
}

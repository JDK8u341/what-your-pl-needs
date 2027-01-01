package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/fixtures"
)

type cCompilerKind int

const (
	cCompilerPOSIXGCC cCompilerKind = iota
	cCompilerPOSIXClang
	cCompilerDarwinGCC
	cCompilerDarwinClang
	cCompilerWinMinGW
	cCompilerWinClang
	cCompilerWinMSVC
)

var (
	ccCacheMu sync.Mutex
	ccCache   = make(map[string]string)

	buildArtifactMu sync.Mutex
	buildKeyLocks   = make(map[string]*sync.Mutex)
)

// EnsureCCompiler discovers a working host C compiler in priority order:
// $CC -> clang -> cc -> gcc, caching the resolved path per $CC value.
func EnsureCCompiler() (string, error) {
	envCC := strings.TrimSpace(os.Getenv("CC"))
	ccCacheMu.Lock()
	if cached, ok := ccCache[envCC]; ok {
		ccCacheMu.Unlock()
		return cached, nil
	}
	ccCacheMu.Unlock()

	candidates := make([]string, 0, 4)
	if envCC != "" {
		candidates = append(candidates, envCC)
	}
	candidates = append(candidates, "clang", "cc", "gcc")

	var tried []string
	for _, cand := range candidates {
		path, err := exec.LookPath(cand)
		if err != nil {
			tried = append(tried, cand)
			continue
		}
		abs, err := filepath.Abs(path)
		if err == nil {
			path = abs
		}
		ccCacheMu.Lock()
		ccCache[envCC] = path
		ccCacheMu.Unlock()
		return path, nil
	}

	return "", fmt.Errorf("no C compiler found (tried %s)", strings.Join(tried, ", "))
}

func detectCCompilerKind(ccPath string) cCompilerKind {
	base := strings.ToLower(filepath.Base(ccPath))
	base = strings.TrimSuffix(base, ".exe")
	switch runtime.GOOS {
	case "windows":
		if base == "cl" {
			return cCompilerWinMSVC
		}
		if strings.Contains(base, "clang") {
			return cCompilerWinClang
		}
		return cCompilerWinMinGW
	case "darwin":
		if strings.Contains(base, "clang") {
			return cCompilerDarwinClang
		}
		return cCompilerDarwinGCC
	default:
		if strings.Contains(base, "clang") {
			return cCompilerPOSIXClang
		}
		return cCompilerPOSIXGCC
	}
}

func sharedLibExt() string {
	switch runtime.GOOS {
	case "windows":
		return ".dll"
	case "darwin":
		return ".dylib"
	default:
		return ".so"
	}
}

func execExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// BuildCFixtureExec compiles embedded/provided C sources into a cached executable.
func BuildCFixtureExec(name string, files map[string][]byte) (string, error) {
	return buildCFixtureArtifact(name, files, false)
}

// BuildCFixtureLib compiles embedded/provided C sources into a cached shared library (.dll/.so/.dylib).
func BuildCFixtureLib(name string, files map[string][]byte) (string, error) {
	return buildCFixtureArtifact(name, files, true)
}

// BuildEmbeddedRingbufHelper compiles fixtures.RingbufCHelperC into a cached executable.
func BuildEmbeddedRingbufHelper() (string, error) {
	return BuildCFixtureExec("ringbuf_c_helper", map[string][]byte{
		"ringbuf_c_helper.c": fixtures.RingbufCHelperC,
	})
}

// BuildEmbeddedFFIFixture compiles fixtures.WypnFFIFixtureH + WypnFFIFixtureC into a cached shared library.
func BuildEmbeddedFFIFixture() (string, error) {
	return BuildCFixtureLib("wypn_ffi_fixture", map[string][]byte{
		"wypn_ffi_fixture.h": fixtures.WypnFFIFixtureH,
		"wypn_ffi_fixture.c": fixtures.WypnFFIFixtureC,
	})
}

func lockForBuildKey(key string) *sync.Mutex {
	buildArtifactMu.Lock()
	defer buildArtifactMu.Unlock()
	m, ok := buildKeyLocks[key]
	if !ok {
		m = &sync.Mutex{}
		buildKeyLocks[key] = m
	}
	return m
}

func buildCFixtureArtifact(name string, files map[string][]byte, shared bool) (string, error) {
	if name == "" {
		return "", fmt.Errorf("empty fixture artifact name")
	}
	if len(files) == 0 {
		return "", fmt.Errorf("no source files provided for %q", name)
	}
	ccPath, err := EnsureCCompiler()
	if err != nil {
		return "", err
	}
	kind := detectCCompilerKind(ccPath)

	fileNames := make([]string, 0, len(files))
	for fn := range files {
		clean := filepath.Clean(filepath.FromSlash(fn))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("fixture source path %q escapes build dir", fn)
		}
		fileNames = append(fileNames, filepath.ToSlash(clean))
	}
	sort.Strings(fileNames)

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "cc=%s|os=%s|arch=%s|shared=%v|name=%s\n", ccPath, runtime.GOOS, runtime.GOARCH, shared, name)
	for _, fn := range fileNames {
		_, _ = fmt.Fprintf(h, "file=%s|len=%d\n", fn, len(files[fn]))
		_, _ = h.Write(files[fn])
	}
	key := hex.EncodeToString(h.Sum(nil))[:20]

	kl := lockForBuildKey(key)
	kl.Lock()
	defer kl.Unlock()

	ext := execExt()
	if shared {
		ext = sharedLibExt()
	}
	safeName := sanitizeFileName(name)
	cacheDir := filepath.Join(os.TempDir(), "wypn-c-cache", key)
	outPath := filepath.Join(cacheDir, safeName+ext)
	if st, err := os.Stat(outPath); err == nil && st.Size() > 0 {
		return outPath, nil
	}

	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", fmt.Errorf("create C cache dir: %w", err)
	}

	var cSources []string
	for _, fn := range fileNames {
		content := files[fn]
		if content == nil {
			// Handle original unnormalized key if caller used backslash or non-cleaned path.
			for k, v := range files {
				if filepath.ToSlash(filepath.Clean(filepath.FromSlash(k))) == fn {
					content = v
					break
				}
			}
		}
		dst := filepath.Join(cacheDir, filepath.FromSlash(fn))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", fmt.Errorf("mkdir for %q: %w", fn, err)
		}
		if err := os.WriteFile(dst, content, 0o644); err != nil {
			return "", fmt.Errorf("write source %q: %w", fn, err)
		}
		if strings.HasSuffix(strings.ToLower(fn), ".c") {
			cSources = append(cSources, filepath.FromSlash(fn))
		}
	}
	if len(cSources) == 0 {
		return "", fmt.Errorf("no .c source files found in fixture %q", name)
	}

	tmpOut := filepath.Join(cacheDir, safeName+".tmp"+ext)
	_ = os.Remove(tmpOut)

	args := buildCompilerArgs(kind, shared, tmpOut, cSources)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ccPath, args...)
	cmd.Dir = cacheDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		return "", fmt.Errorf("compile %q with %s %v failed: %w\nstdout: %s\nstderr: %s",
			name, ccPath, args, err, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}

	if err := os.Rename(tmpOut, outPath); err != nil {
		// On Windows, if another process raced or rename failed, fallback check.
		if _, stErr := os.Stat(outPath); stErr != nil {
			return "", fmt.Errorf("finalize compiled artifact %q: %w", outPath, err)
		}
		_ = os.Remove(tmpOut)
	}
	return outPath, nil
}

func buildCompilerArgs(kind cCompilerKind, shared bool, outPath string, sources []string) []string {
	var args []string
	if shared {
		switch kind {
		case cCompilerWinMSVC:
			args = append(args, "/nologo", "/LD", "/O2", "/Fe:"+outPath)
		case cCompilerWinMinGW:
			args = append(args, "-shared", "-O2", "-static-libgcc", "-o", outPath)
		case cCompilerWinClang:
			args = append(args, "-shared", "-O2", "-o", outPath)
		case cCompilerDarwinGCC, cCompilerDarwinClang:
			args = append(args, "-dynamiclib", "-fPIC", "-O2", "-o", outPath)
		default:
			args = append(args, "-shared", "-fPIC", "-O2", "-o", outPath)
		}
	} else {
		switch kind {
		case cCompilerWinMSVC:
			args = append(args, "/nologo", "/O2", "/Fe:"+outPath)
		case cCompilerWinMinGW:
			args = append(args, "-O2", "-static-libgcc", "-o", outPath)
		default:
			args = append(args, "-O2", "-o", outPath)
		}
	}
	args = append(args, sources...)
	return args
}

package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const (
	maxReproTextBytes         = 2 * 1024 * 1024 // 2 MiB cap for actual.txt/stderr.txt in repro bundles
	maxReproStreamFullBytes   = 1 * 1024 * 1024 // 1 MiB cap for full StdinGen capture in stdin.bin
	maxReproStreamSampleBytes = 64 * 1024       // 64 KiB head sample when StdinGen exceeds 1 MiB
	maxReproSandboxFileBytes  = 2 * 1024 * 1024 // 2 MiB per sandbox fixture file
	maxReproSandboxTotalBytes = 8 * 1024 * 1024 // 8 MiB total sandbox snapshot budget
	maxReproSubcallBytes      = 512 * 1024      // 512 KiB cap per saved subcall stdin/stdout/stderr file
	maxReproSubcallsSaved     = 50              // Max subcall payload sets written to disk (always includes the last subcall)
)

// ReproOmittedFile records a sandbox fixture file omitted from the repro snapshot due to size bounds.
type ReproOmittedFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Reason    string `json:"reason"`
}

// ReproSubcallMeta describes one secondary act.Invoke subprocess execution inside meta.json.
type ReproSubcallMeta struct {
	Index        int      `json:"index"`
	Command      []string `json:"command"`
	ExitCode     int      `json:"exit_code"`
	DurationMS   float64  `json:"duration_ms"`
	PeakRSSBytes uint64   `json:"peak_rss_bytes"`
	TimedOut     bool     `json:"timed_out,omitempty"`
	StartErr     string   `json:"start_err,omitempty"`
	StdinBytes   int      `json:"stdin_bytes"`
	StdoutBytes  int      `json:"stdout_bytes"`
	StderrBytes  int      `json:"stderr_bytes"`
	StdinFile    string   `json:"stdin_file,omitempty"`
	StdoutFile   string   `json:"stdout_file,omitempty"`
	StderrFile   string   `json:"stderr_file,omitempty"`
}

// ReproSubcall holds both metadata and raw payloads for a recorded act.Invoke sub-call.
type ReproSubcall struct {
	Index        int
	Command      []string
	ExitCode     int
	Duration     time.Duration
	PeakRSSBytes uint64
	TimedOut     bool
	StartErr     string
	Stdin        []byte
	Stdout       []byte
	Stderr       []byte
}

// ReproMeta is serialized as meta.json inside .wypn-repro/<id>-<case>/.
type ReproMeta struct {
	ChallengeID       int                `json:"challenge_id"`
	Slug              string             `json:"slug"`
	CaseName          string             `json:"case_name"`
	Category          string             `json:"category"`
	Gate              int                `json:"gate"`
	Command           []string           `json:"command"`
	EnvOverrides      map[string]string  `json:"env_overrides,omitempty"`
	UnsetEnv          []string           `json:"unset_env,omitempty"`
	ExitCode          int                `json:"exit_code"`
	DurationMS        float64            `json:"duration_ms"`
	PeakRSSBytes      uint64             `json:"peak_rss_bytes"`
	PeakRSSLowerBytes *uint64            `json:"peak_rss_lower_bytes,omitempty"`
	RSSIndeterminate  bool               `json:"rss_indeterminate,omitempty"`
	TimedOut          bool               `json:"timed_out"`
	Oracle            string             `json:"oracle,omitempty"`
	FailureReason     string             `json:"failure_reason"`
	InvocationCount   int                `json:"invocation_count,omitempty"`
	FailedInvocation  string             `json:"failed_invocation,omitempty"`
	StdinStreamed     bool               `json:"stdin_streamed,omitempty"`
	StdinBytes        int64              `json:"stdin_bytes,omitempty"`
	StdinSHA256       string             `json:"stdin_sha256,omitempty"`
	StdinTruncated    bool               `json:"stdin_truncated,omitempty"`
	StdinSampleFile   string             `json:"stdin_sample_file,omitempty"`
	SandboxDir        string             `json:"sandbox_dir,omitempty"`
	SandboxFiles      []string           `json:"sandbox_files,omitempty"`
	SandboxOmitted    []ReproOmittedFile `json:"sandbox_omitted,omitempty"`
	Subcalls          []ReproSubcallMeta `json:"subcalls,omitempty"`
	Notes             []string           `json:"notes,omitempty"`
	CreatedAt         string             `json:"created_at"`
}

// ReproBundle holds all artifacts to write on a test case failure.
type ReproBundle struct {
	Meta            ReproMeta
	Stdin           []byte
	StdinSample     []byte // Populated when StdinTruncated is true (first 64 KiB of StdinGen stream)
	Expected        string
	Actual          []byte
	Stderr          []byte
	UsesSandbox     bool
	SandboxFixtures []suites.FixtureFile
	SandboxSetupFS  func(dir string) error
	Subcalls        []ReproSubcall
	Notes           []string
}

// WriteReproBundle persists a replayable failure bundle into <reproRoot>/<id>-<safe_case>/.
// Returns the bundle directory path.
func WriteReproBundle(reproRoot string, bundle ReproBundle) (string, error) {
	if reproRoot == "" {
		return "", nil
	}
	dirName := fmt.Sprintf("%02d-%s", bundle.Meta.ChallengeID, sanitizeFileName(bundle.Meta.CaseName))
	dir := filepath.Join(reproRoot, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create repro dir %q: %w", dir, err)
	}

	// Clean stale artifacts from any previous failure of the same case.
	_ = os.RemoveAll(filepath.Join(dir, "sandbox"))
	_ = os.Remove(filepath.Join(dir, "stdin_sample.bin"))
	if existing, err := os.ReadDir(dir); err == nil {
		for _, ent := range existing {
			if strings.HasPrefix(ent.Name(), "subcall_") {
				_ = os.Remove(filepath.Join(dir, ent.Name()))
			}
		}
	}

	meta := bundle.Meta
	if len(bundle.Notes) > 0 {
		meta.Notes = append(meta.Notes, bundle.Notes...)
	}
	if meta.CreatedAt == "" {
		meta.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if meta.InvocationCount <= 0 {
		meta.InvocationCount = 1 + len(bundle.Subcalls)
	}

	// 1. Persist stdin (full stdin.bin, or bounded 64 KiB stdin_sample.bin when streamed input > 1 MiB).
	if meta.StdinTruncated {
		sample := bundle.StdinSample
		if len(sample) > maxReproStreamSampleBytes {
			sample = sample[:maxReproStreamSampleBytes]
		}
		meta.StdinSampleFile = "stdin_sample.bin"
		if err := os.WriteFile(filepath.Join(dir, "stdin_sample.bin"), sample, 0o644); err != nil {
			return "", fmt.Errorf("write stdin_sample.bin: %w", err)
		}
		// Remove stale stdin.bin so callers do not confuse a truncated sample with full stdin.
		_ = os.Remove(filepath.Join(dir, "stdin.bin"))
		meta.Notes = append(meta.Notes, fmt.Sprintf(
			"streamed stdin (%d bytes, sha256=%s) exceeded %d-byte full capture cap; saved first %d bytes in stdin_sample.bin",
			meta.StdinBytes, meta.StdinSHA256, maxReproStreamFullBytes, len(sample),
		))
	} else {
		if meta.StdinBytes == 0 && len(bundle.Stdin) > 0 {
			meta.StdinBytes = int64(len(bundle.Stdin))
		}
		if meta.StdinSHA256 == "" && len(bundle.Stdin) > 0 {
			sum := sha256.Sum256(bundle.Stdin)
			meta.StdinSHA256 = hex.EncodeToString(sum[:])
		}
		if err := os.WriteFile(filepath.Join(dir, "stdin.bin"), bundle.Stdin, 0o644); err != nil {
			return "", fmt.Errorf("write stdin.bin: %w", err)
		}
	}

	// 2. Snapshot initial fs-sandbox input fixtures (bounded <= 2 MiB/file, <= 8 MiB total).
	if bundle.UsesSandbox {
		files, omitted, notes, err := snapshotSandboxFixtures(filepath.Join(dir, "sandbox"), bundle.SandboxFixtures, bundle.SandboxSetupFS)
		if err != nil {
			meta.Notes = append(meta.Notes, fmt.Sprintf("sandbox fixture snapshot failed: %v", err))
		} else {
			meta.SandboxDir = "sandbox"
			meta.SandboxFiles = files
			meta.SandboxOmitted = omitted
			meta.Notes = append(meta.Notes, notes...)
		}
	}

	// 3. Persist secondary act.Invoke sub-calls (metadata for all; bounded payload files for up to maxReproSubcallsSaved + last).
	if len(bundle.Subcalls) > 0 {
		meta.Subcalls = make([]ReproSubcallMeta, 0, len(bundle.Subcalls))
		skippedPayloads := 0
		for i, sc := range bundle.Subcalls {
			idx := sc.Index
			if idx <= 0 {
				idx = i + 1
			}
			sm := ReproSubcallMeta{
				Index:        idx,
				Command:      sc.Command,
				ExitCode:     sc.ExitCode,
				DurationMS:   durationMS(sc.Duration),
				PeakRSSBytes: sc.PeakRSSBytes,
				TimedOut:     sc.TimedOut,
				StartErr:     sc.StartErr,
				StdinBytes:   len(sc.Stdin),
				StdoutBytes:  len(sc.Stdout),
				StderrBytes:  len(sc.Stderr),
			}
			savePayload := i < maxReproSubcallsSaved-1 || i == len(bundle.Subcalls)-1
			if savePayload {
				prefix := fmt.Sprintf("subcall_%d", idx)
				stdinName := prefix + "_stdin.bin"
				stdoutName := prefix + "_stdout.txt"
				stderrName := prefix + "_stderr.txt"
				if err := os.WriteFile(filepath.Join(dir, stdinName), capBytes(sc.Stdin, maxReproSubcallBytes), 0o644); err == nil {
					sm.StdinFile = stdinName
				}
				if err := os.WriteFile(filepath.Join(dir, stdoutName), capBytes(sc.Stdout, maxReproSubcallBytes), 0o644); err == nil {
					sm.StdoutFile = stdoutName
				}
				if err := os.WriteFile(filepath.Join(dir, stderrName), capBytes(sc.Stderr, maxReproSubcallBytes), 0o644); err == nil {
					sm.StderrFile = stderrName
				}
			} else {
				skippedPayloads++
			}
			meta.Subcalls = append(meta.Subcalls, sm)
		}
		if skippedPayloads > 0 {
			meta.Notes = append(meta.Notes, fmt.Sprintf(
				"%d intermediate subcall payload files omitted (cap=%d); final subcall payload was always preserved",
				skippedPayloads, maxReproSubcallsSaved,
			))
		}
	}

	// 4. Persist expected/actual/stderr and finalized meta.json.
	if err := os.WriteFile(filepath.Join(dir, "expected.txt"), []byte(bundle.Expected), 0o644); err != nil {
		return "", fmt.Errorf("write expected.txt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "actual.txt"), capBytes(bundle.Actual, maxReproTextBytes), 0o644); err != nil {
		return "", fmt.Errorf("write actual.txt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stderr.txt"), capBytes(bundle.Stderr, maxReproTextBytes), 0o644); err != nil {
		return "", fmt.Errorf("write stderr.txt: %w", err)
	}

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal repro meta.json: %w", err)
	}
	metaBytes = append(metaBytes, '\n')
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), metaBytes, 0o644); err != nil {
		return "", fmt.Errorf("write meta.json: %w", err)
	}

	return dir, nil
}

// snapshotSandboxFixtures recreates the initial pre-execution fs-sandbox into a temporary directory
// and copies bounded input fixtures into dstDir (<= 2 MiB/file, <= 8 MiB total).
func snapshotSandboxFixtures(
	dstDir string,
	fixtures []suites.FixtureFile,
	setupFS func(dir string) error,
) (savedFiles []string, omitted []ReproOmittedFile, notes []string, err error) {
	srcDir, cleanup, err := prepareSandbox(fixtures, setupFS)
	if err != nil {
		return nil, nil, nil, err
	}
	defer cleanup()

	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return nil, nil, nil, err
	}

	type walkEntry struct {
		rel  string
		abs  string
		info fs.FileInfo
		dir  bool
	}
	var entries []walkEntry
	if err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == srcDir {
			return nil
		}
		rel, rerr := filepath.Rel(srcDir, p)
		if rerr != nil {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		entries = append(entries, walkEntry{
			rel:  filepath.ToSlash(rel),
			abs:  p,
			info: info,
			dir:  d.IsDir(),
		})
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var totalCopied int64
	for _, ent := range entries {
		target := filepath.Join(dstDir, filepath.FromSlash(ent.rel))
		if ent.dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, nil, nil, err
			}
			continue
		}
		if ent.info.Mode()&os.ModeSymlink != 0 {
			omitted = append(omitted, ReproOmittedFile{
				Path:      ent.rel,
				SizeBytes: ent.info.Size(),
				Reason:    "symlink omitted from repro snapshot",
			})
			continue
		}
		sz := ent.info.Size()
		if sz > maxReproSandboxFileBytes {
			omitted = append(omitted, ReproOmittedFile{
				Path:      ent.rel,
				SizeBytes: sz,
				Reason:    fmt.Sprintf("exceeds per-file snapshot cap (%d bytes)", maxReproSandboxFileBytes),
			})
			continue
		}
		if totalCopied+sz > maxReproSandboxTotalBytes {
			omitted = append(omitted, ReproOmittedFile{
				Path:      ent.rel,
				SizeBytes: sz,
				Reason:    fmt.Sprintf("exceeds total sandbox snapshot cap (%d bytes)", maxReproSandboxTotalBytes),
			})
			continue
		}
		data, rerr := os.ReadFile(ent.abs)
		if rerr != nil {
			omitted = append(omitted, ReproOmittedFile{
				Path:      ent.rel,
				SizeBytes: sz,
				Reason:    fmt.Sprintf("read error: %v", rerr),
			})
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, nil, nil, err
		}
		mode := ent.info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(target, data, mode); err != nil {
			return nil, nil, nil, err
		}
		totalCopied += int64(len(data))
		savedFiles = append(savedFiles, ent.rel)
	}

	if len(omitted) > 0 {
		notes = append(notes, fmt.Sprintf("%d large/non-regular sandbox fixture(s) omitted from sandbox/ snapshot (see sandbox_omitted)", len(omitted)))
	}
	return savedFiles, omitted, notes, nil
}

func sanitizeFileName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unnamed"
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "case"
	}
	return out
}

func capBytes(b []byte, limit int) []byte {
	if len(b) <= limit {
		return b
	}
	suffix := fmt.Sprintf("\n... [truncated %d bytes]\n", len(b)-limit)
	out := make([]byte, 0, limit+len(suffix))
	out = append(out, b[:limit]...)
	out = append(out, suffix...)
	return out
}

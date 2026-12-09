package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxReproTextBytes = 2 * 1024 * 1024 // 2 MiB cap for actual.txt/stderr.txt in repro bundles

// ReproMeta is serialized as meta.json inside .wypn-repro/<id>-<case>/.
type ReproMeta struct {
	ChallengeID   int               `json:"challenge_id"`
	Slug          string            `json:"slug"`
	CaseName      string            `json:"case_name"`
	Category      string            `json:"category"`
	Gate          int               `json:"gate"`
	Command       []string          `json:"command"`
	EnvOverrides  map[string]string `json:"env_overrides,omitempty"`
	UnsetEnv      []string          `json:"unset_env,omitempty"`
	ExitCode      int               `json:"exit_code"`
	DurationMS    float64           `json:"duration_ms"`
	PeakRSSBytes  uint64            `json:"peak_rss_bytes"`
	TimedOut      bool              `json:"timed_out"`
	Oracle        string            `json:"oracle,omitempty"`
	FailureReason string            `json:"failure_reason"`
	StdinStreamed bool              `json:"stdin_streamed,omitempty"`
	CreatedAt     string            `json:"created_at"`
}

// ReproBundle holds all artifacts to write on a test case failure.
type ReproBundle struct {
	Meta     ReproMeta
	Stdin    []byte
	Expected string
	Actual   []byte
	Stderr   []byte
}

// WriteReproBundle persists a failure bundle into <reproRoot>/<id>-<safe_case>/.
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

	if bundle.Meta.CreatedAt == "" {
		bundle.Meta.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	metaBytes, err := json.MarshalIndent(bundle.Meta, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal repro meta.json: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	if err := os.WriteFile(filepath.Join(dir, "meta.json"), metaBytes, 0o644); err != nil {
		return "", fmt.Errorf("write meta.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stdin.bin"), bundle.Stdin, 0o644); err != nil {
		return "", fmt.Errorf("write stdin.bin: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "expected.txt"), []byte(bundle.Expected), 0o644); err != nil {
		return "", fmt.Errorf("write expected.txt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "actual.txt"), capBytes(bundle.Actual, maxReproTextBytes), 0o644); err != nil {
		return "", fmt.Errorf("write actual.txt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stderr.txt"), capBytes(bundle.Stderr, maxReproTextBytes), 0o644); err != nil {
		return "", fmt.Errorf("write stderr.txt: %w", err)
	}

	return dir, nil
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

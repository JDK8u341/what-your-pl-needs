package report

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/harness"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

func TestBuildMetricsProgressStagesAndDPHealth(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	run := harness.RunResult{
		StartedAt:  now,
		FinishedAt: now.Add(1500 * time.Millisecond),
		Baseline: harness.Baseline{
			Calibrated: true,
			MBaseBytes: 10 * 1024 * 1024,
			TBootMS:    12.5,
		},
		Challenges: []harness.ChallengeResult{
			// Out-of-order intentionally to verify sorting
			{
				ID: 4, Slug: "headtail", Stage: 1, HostTier: "L1",
				DesignPressures: []string{"DP-06", "DP-07"},
				Status:          harness.StatusPass, Build: harness.BuildResult{OK: true},
				Gate1Passed: true, Gate2Passed: true,
				PeakWorkingRSSBytes: 2 * 1024 * 1024, TotalDurationMS: 40,
			},
			{
				ID: 1, Slug: "mininl", Stage: 1, HostTier: "L0",
				DesignPressures: []string{"DP-01", "DP-06"},
				Status:          harness.StatusPass, Build: harness.BuildResult{OK: true},
				Gate1Passed: true, Gate2Passed: true,
				PeakWorkingRSSBytes: 1 * 1024 * 1024, TotalDurationMS: 30,
			},
			{
				ID: 2, Slug: "utf8check", Stage: 1, HostTier: "L0",
				DesignPressures: []string{"DP-02", "DP-06"},
				Status:          harness.StatusPass, Build: harness.BuildResult{OK: true},
				Gate1Passed: true, Gate2Passed: true,
				PeakWorkingRSSBytes: 1 * 1024 * 1024, TotalDurationMS: 25,
			},
			{
				ID: 3, Slug: "envsubst", Stage: 1, HostTier: "L1",
				DesignPressures: []string{"DP-04"},
				Status:          harness.StatusFailGate1, Build: harness.BuildResult{OK: true},
				Gate1Passed: false, Gate2Passed: false,
				Cases: []harness.CaseResult{{
					Name: "missing-var", Category: suites.CategoryConformance, Gate: 1,
					Passed: false, Message: "exit code mismatch", ReproDir: ".wypn-repro/03-missing-var",
				}},
				TotalDurationMS: 10,
			},
			{
				ID: 11, Slug: "jsoncodec", Stage: 2, HostTier: "L1",
				DesignPressures: []string{"DP-02", "DP-03"},
				Status:          harness.StatusFailGate2, Build: harness.BuildResult{OK: true},
				Gate1Passed: true, Gate2Passed: false,
				TotalDurationMS: 90,
			},
		},
	}

	lang := config.LanguageConfig{Name: "TestLang", Version: "0.1", Paradigm: "functional", HostRuntime: "native"}
	rep := Build(lang, run, false)

	// Passed = 3 (#1, #2, #4), Progress = 2 (#1 and #2 contiguous; #3 failed!)
	if rep.Summary.Passed != 3 {
		t.Fatalf("Passed = %d, want 3", rep.Summary.Passed)
	}
	if rep.Summary.Progress != 2 {
		t.Fatalf("Progress = %d, want 2", rep.Summary.Progress)
	}
	if rep.Summary.Failed != 2 {
		t.Fatalf("Failed = %d, want 2", rep.Summary.Failed)
	}

	// Stage breakdown
	if len(rep.Stages) != 2 || rep.Stages[0].Stage != 1 || rep.Stages[0].Passed != 3 || rep.Stages[1].Stage != 2 || rep.Stages[1].Failed != 1 {
		t.Fatalf("unexpected stages: %+v", rep.Stages)
	}

	// DP health checks
	dpByCode := make(map[string]DPHealth)
	for _, d := range rep.DPHealth {
		dpByCode[d.Code] = d
	}
	if dpByCode["DP-06"].Health != "HEALTHY" || dpByCode["DP-06"].Passed != 3 {
		t.Fatalf("DP-06 health = %+v, want HEALTHY 3/3", dpByCode["DP-06"])
	}
	if dpByCode["DP-02"].Health != "DEGRADED" {
		t.Fatalf("DP-02 health = %+v, want DEGRADED", dpByCode["DP-02"])
	}
	if dpByCode["DP-04"].Health != "FAILING" {
		t.Fatalf("DP-04 health = %+v, want FAILING", dpByCode["DP-04"])
	}

	// Terminal output renders cleanly without ANSI codes when NoColor=true
	var buf bytes.Buffer
	RenderTerminal(&buf, rep, RenderOptions{NoColor: true})
	out := buf.String()
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("unexpected ANSI escape sequence when NoColor=true")
	}
	for _, wantSub := range []string{"TestLang 0.1", "Passed: 3 / 5", "Progress: 2", "DP-06", "HEALTHY", ".wypn-repro/03-missing-var"} {
		if !strings.Contains(out, wantSub) {
			t.Fatalf("terminal output missing %q:\n%s", wantSub, out)
		}
	}

	// JSON output round-trips cleanly
	jsonPath := filepath.Join(t.TempDir(), "out", "report.json")
	if err := WriteJSON(jsonPath, rep); err != nil {
		t.Fatalf("WriteJSON failed: %v", err)
	}
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("read report.json: %v", err)
	}
	var decoded Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal report.json: %v", err)
	}
	if decoded.Schema != SchemaVersion || decoded.Summary.Progress != 2 || decoded.Summary.Passed != 3 {
		t.Fatalf("decoded report mismatch: %+v", decoded.Summary)
	}
}

func TestProgressZeroWhenFirstChallengeFails(t *testing.T) {
	run := harness.RunResult{
		Challenges: []harness.ChallengeResult{
			{ID: 1, Slug: "mininl", Stage: 1, Status: harness.StatusFailGate1},
			{ID: 2, Slug: "utf8check", Stage: 1, Status: harness.StatusPass},
			{ID: 3, Slug: "envsubst", Stage: 1, Status: harness.StatusPass},
		},
	}
	rep := Build(config.LanguageConfig{Name: "X"}, run, false)
	if rep.Summary.Passed != 2 || rep.Summary.Progress != 0 {
		t.Fatalf("got Passed=%d Progress=%d, want Passed=2 Progress=0", rep.Summary.Passed, rep.Summary.Progress)
	}
}

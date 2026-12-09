package report

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/harness"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const SchemaVersion = "wypn-report/v1"

// Summary holds top-level scoring metrics (Passed and Progress) and counts.
type Summary struct {
	Executed      int  `json:"executed"`
	Passed        int  `json:"passed"`
	PassNoStress  int  `json:"pass_no_stress,omitempty"`
	Failed        int  `json:"failed"`
	Progress      int  `json:"progress"`
	StressSkipped bool `json:"stress_skipped,omitempty"`
}

// StageSummary aggregates pass/fail counts for one developmental stage (1..10).
type StageSummary struct {
	Stage        int    `json:"stage"`
	Name         string `json:"name"`
	Executed     int    `json:"executed"`
	Passed       int    `json:"passed"`
	PassNoStress int    `json:"pass_no_stress,omitempty"`
	Failed       int    `json:"failed"`
}

// DPHealth aggregates health across all executed challenges tagged with a given DP-* code.
type DPHealth struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	Executed     int    `json:"executed"`
	Passed       int    `json:"passed"`
	PassNoStress int    `json:"pass_no_stress,omitempty"`
	Failed       int    `json:"failed"`
	Health       string `json:"health"` // HEALTHY | PARTIAL_NO_STRESS | DEGRADED | FAILING
}

// Report is the complete structured evaluation report serialized to report.json.
type Report struct {
	Schema      string                    `json:"schema"`
	GeneratedAt string                    `json:"generated_at"`
	DurationMS  float64                   `json:"duration_ms"`
	Language    config.LanguageConfig     `json:"language"`
	Baseline    harness.Baseline          `json:"baseline"`
	Summary     Summary                   `json:"summary"`
	Stages      []StageSummary            `json:"stages"`
	DPHealth    []DPHealth                `json:"dp_health"`
	Challenges  []harness.ChallengeResult `json:"challenges"`
}

// Build constructs a Report from a completed harness.RunResult.
func Build(lang config.LanguageConfig, run harness.RunResult, stressSkipped bool) *Report {
	challenges := make([]harness.ChallengeResult, len(run.Challenges))
	copy(challenges, run.Challenges)
	sort.Slice(challenges, func(i, j int) bool { return challenges[i].ID < challenges[j].ID })

	summary := Summary{
		Executed:      len(challenges),
		StressSkipped: stressSkipped,
	}

	passedByID := make(map[int]bool, len(challenges))
	stageMap := make(map[int]*StageSummary)
	dpMap := make(map[string]*DPHealth)

	for _, ch := range challenges {
		st, ok := stageMap[ch.Stage]
		if !ok {
			st = &StageSummary{
				Stage: ch.Stage,
				Name:  suites.StageName(ch.Stage),
			}
			stageMap[ch.Stage] = st
		}
		st.Executed++

		switch ch.Status {
		case harness.StatusPass:
			summary.Passed++
			st.Passed++
			passedByID[ch.ID] = true
		case harness.StatusPassNoStress:
			summary.PassNoStress++
			st.PassNoStress++
		default:
			summary.Failed++
			st.Failed++
		}

		// Deduplicate DP tags within a single challenge just in case.
		seenDP := make(map[string]bool, len(ch.DesignPressures))
		for _, dp := range ch.DesignPressures {
			if seenDP[dp] {
				continue
			}
			seenDP[dp] = true
			h, ok := dpMap[dp]
			if !ok {
				h = &DPHealth{
					Code: dp,
					Name: suites.DPName(dp),
				}
				dpMap[dp] = h
			}
			h.Executed++
			switch ch.Status {
			case harness.StatusPass:
				h.Passed++
			case harness.StatusPassNoStress:
				h.PassNoStress++
			default:
				h.Failed++
			}
		}
	}

	// Progress = max contiguous challenge ID k starting from #1 where #1..#k all have StatusPass.
	progress := 0
	for id := 1; passedByID[id]; id++ {
		progress = id
	}
	summary.Progress = progress

	stages := make([]StageSummary, 0, len(stageMap))
	for _, st := range stageMap {
		stages = append(stages, *st)
	}
	sort.Slice(stages, func(i, j int) bool { return stages[i].Stage < stages[j].Stage })

	dps := make([]DPHealth, 0, len(dpMap))
	for _, h := range dpMap {
		switch {
		case h.Failed == 0 && h.PassNoStress == 0:
			h.Health = "HEALTHY"
		case h.Failed == 0 && h.PassNoStress > 0:
			h.Health = "PARTIAL_NO_STRESS"
		case h.Passed > 0 || h.PassNoStress > 0:
			h.Health = "DEGRADED"
		default:
			h.Health = "FAILING"
		}
		dps = append(dps, *h)
	}
	sort.Slice(dps, func(i, j int) bool { return dps[i].Code < dps[j].Code })

	var totalMS float64
	if !run.StartedAt.IsZero() && !run.FinishedAt.IsZero() {
		totalMS = float64(run.FinishedAt.Sub(run.StartedAt)) / float64(time.Millisecond)
	}

	genAt := run.FinishedAt
	if genAt.IsZero() {
		genAt = time.Now().UTC()
	}

	return &Report{
		Schema:      SchemaVersion,
		GeneratedAt: genAt.UTC().Format(time.RFC3339),
		DurationMS:  totalMS,
		Language:    lang,
		Baseline:    run.Baseline,
		Summary:     summary,
		Stages:      stages,
		DPHealth:    dps,
		Challenges:  challenges,
	}
}

// WriteJSON writes the report as pretty-printed JSON to path, creating parent directories if needed.
func WriteJSON(path string, rep *Report) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create report dir %q: %w", dir, err)
		}
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report JSON: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write report %q: %w", path, err)
	}
	return nil
}

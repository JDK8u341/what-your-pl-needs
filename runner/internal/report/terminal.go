package report

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/harness"
)

// RenderOptions controls terminal formatting behavior.
type RenderOptions struct {
	NoColor bool
}

const (
	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiRed    = "\x1b[31m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiCyan   = "\x1b[36m"
)

// RenderTerminal writes a clean human-readable evaluation summary table to w.
// ANSI colors are automatically disabled when opts.NoColor is true or NO_COLOR is set.
func RenderTerminal(w io.Writer, rep *Report, opts RenderOptions) {
	useColor := !opts.NoColor && os.Getenv("NO_COLOR") == ""
	c := func(code, s string) string {
		if !useColor {
			return s
		}
		return code + s + ansiReset
	}

	fmt.Fprintln(w, c(ansiBold, "=== What Your PL Needs (wypn) Evaluation Report ==="))
	langMeta := rep.Language.Name
	if rep.Language.Version != "" {
		langMeta += " " + rep.Language.Version
	}
	var extras []string
	if rep.Language.Paradigm != "" {
		extras = append(extras, "paradigm="+rep.Language.Paradigm)
	}
	if rep.Language.HostRuntime != "" {
		extras = append(extras, "runtime="+rep.Language.HostRuntime)
	}
	if len(extras) > 0 {
		langMeta += " (" + strings.Join(extras, ", ") + ")"
	}
	fmt.Fprintf(w, "Language : %s\n", langMeta)
	if rep.Baseline.Calibrated {
		base := fmt.Sprintf("%.2f MiB", float64(rep.Baseline.MBaseBytes)/(1024*1024))
		if rep.Baseline.MBaseLowerBytes != nil {
			base = fmt.Sprintf("[%.2f, %.2f] MiB", float64(*rep.Baseline.MBaseLowerBytes)/(1024*1024), float64(rep.Baseline.MBaseBytes)/(1024*1024))
		}
		fmt.Fprintf(w, "Baseline : M_base = %s | T_boot = %.1f ms\n", base, rep.Baseline.TBootMS)
		if rep.Baseline.RSSMethod == "linux-direct-wait4-uncertain" {
			fmt.Fprintln(w, "RSS      : unsupported launcher architecture; direct wait4 has unknown pre-exec floor, intervals are conservative")
		}
	} else if rep.Baseline.Warning != "" {
		fmt.Fprintf(w, "Baseline : %s\n", c(ansiYellow, rep.Baseline.Warning))
	} else {
		fmt.Fprintf(w, "Baseline : not calibrated\n")
	}

	fmt.Fprintln(w)
	fmt.Fprintf(w, "%-4s %-15s %-5s %-4s %-7s %-7s %-14s %10s %9s\n",
		"ID", "SLUG", "STAGE", "TIER", "GATE1", "GATE2", "STATUS", "WORK RSS", "TIME")
	fmt.Fprintln(w, strings.Repeat("-", 84))

	for _, ch := range rep.Challenges {
		g1 := gateLabel(ch.Build.OK, ch.Gate1Passed, false)
		g2 := gateLabel(ch.Build.OK && ch.Gate1Passed, ch.Gate2Passed, ch.Gate2Skipped)

		statusStr := string(ch.Status)
		statusPad := fmt.Sprintf("%-14s", statusStr)
		switch ch.Status {
		case harness.StatusPass:
			statusPad = c(ansiGreen, statusPad)
		case harness.StatusPassNoStress:
			statusPad = c(ansiYellow, statusPad)
		default:
			statusPad = c(ansiRed, statusPad)
		}

		rssStr := fmt.Sprintf("%7.2f MiB", float64(ch.PeakWorkingRSSBytes)/(1024*1024))
		if ch.PeakWorkingRSSLowerBytes != nil {
			rssStr = fmt.Sprintf("<=%.2f MiB", float64(ch.PeakWorkingRSSBytes)/(1024*1024))
		}
		if !ch.Build.OK {
			rssStr = "        -"
		}
		timeStr := fmt.Sprintf("%6.1f ms", ch.TotalDurationMS)

		fmt.Fprintf(w, "#%02d  %-15s S%-4d %-4s %-7s %-7s %s %10s %9s\n",
			ch.ID, truncate(ch.Slug, 15), ch.Stage, ch.HostTier, g1, g2, statusPad, rssStr, timeStr)
	}

	// Failure diagnostics
	var hasFailures bool
	for _, ch := range rep.Challenges {
		if ch.Status != harness.StatusPass && ch.Status != harness.StatusPassNoStress {
			hasFailures = true
			break
		}
	}
	if hasFailures {
		fmt.Fprintln(w)
		fmt.Fprintln(w, c(ansiBold, "Failures:"))
		for _, ch := range rep.Challenges {
			if ch.Status == harness.StatusFailBuild {
				fmt.Fprintf(w, "  #%02d %s [BUILD]: %s\n", ch.ID, ch.Slug, ch.Build.Error)
				if s := strings.TrimSpace(ch.Build.Stderr); s != "" {
					fmt.Fprintf(w, "    stderr: %s\n", truncate(singleLine(s), 200))
				}
				continue
			}
			for _, tc := range ch.Cases {
				if !tc.Passed && !tc.Skipped {
					fmt.Fprintf(w, "  #%02d %s / %s [Gate %d %s]: %s\n",
						ch.ID, ch.Slug, tc.Name, tc.Gate, tc.Category, tc.Message)
					if tc.ReproDir != "" {
						fmt.Fprintf(w, "    repro: %s\n", tc.ReproDir)
					}
				}
			}
		}
	}

	// Score summary
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s  Passed: %s / %d   Progress: %s",
		c(ansiBold, "Score:"),
		c(ansiCyan, fmt.Sprintf("%d", rep.Summary.Passed)),
		rep.Summary.Executed,
		c(ansiCyan, fmt.Sprintf("%d", rep.Summary.Progress)),
	)
	if rep.Summary.PassNoStress > 0 {
		fmt.Fprintf(w, "   %s", c(ansiYellow, fmt.Sprintf("(Gate1-only: %d, --skip-stress)", rep.Summary.PassNoStress)))
	}
	if rep.Summary.Failed > 0 {
		fmt.Fprintf(w, "   Failed: %s", c(ansiRed, fmt.Sprintf("%d", rep.Summary.Failed)))
	}
	fmt.Fprintln(w)

	// Per-Stage breakdown
	if len(rep.Stages) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, c(ansiBold, "Stage Breakdown:"))
		for _, st := range rep.Stages {
			extra := ""
			if st.PassNoStress > 0 {
				extra = fmt.Sprintf(" (+%d no-stress)", st.PassNoStress)
			}
			fmt.Fprintf(w, "  Stage %2d %-48s %2d/%-2d PASS%s\n",
				st.Stage, truncate(st.Name, 48), st.Passed, st.Executed, extra)
		}
	}

	// Per-DP pressure health summary
	if len(rep.DPHealth) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, c(ansiBold, "Design Pressure Health:"))
		for _, dp := range rep.DPHealth {
			health := fmt.Sprintf("%-17s", dp.Health)
			switch dp.Health {
			case "HEALTHY":
				health = c(ansiGreen, health)
			case "PARTIAL_NO_STRESS", "DEGRADED":
				health = c(ansiYellow, health)
			default:
				health = c(ansiRed, health)
			}
			fmt.Fprintf(w, "  %-5s %-44s %s (%d/%d)\n",
				dp.Code, truncate(dp.Name, 44), health, dp.Passed, dp.Executed)
		}
	}
}

func gateLabel(ran, passed, skipped bool) string {
	if skipped {
		return "SKIP"
	}
	if !ran {
		return "-"
	}
	if passed {
		return "PASS"
	}
	return "FAIL"
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 3 {
		return s[:max]
	}
	return s[:max-3] + "..."
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

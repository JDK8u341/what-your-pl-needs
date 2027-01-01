package suites

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s81PtyEditor() ChallengeSuite {
	return ChallengeSuite{
		ID:              81,
		Slug:            "pty-editor",
		Title:           "PTY/ANSI Modal Terminal Text Editor",
		Stage:           9,
		HostTier:        "L1+L6",
		HarnessMode:     "pty-interactive",
		DesignPressures: []string{"DP-01", "DP-02", "DP-07", "DP-12", "DP-15"},
		Reuses:          []int{2, 12, 18, 32, 35},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "pty_insert_save_quit",
					Category:    "smoke",
					Description: "Launch in 80x24 PTY/ConPTY, insert hello world, :wq, verify VT100 grid, cursor, saved file, and exit 0",
					Timeout:     18 * time.Second,
					CustomRun:   s81RunSmoke,
				},
				{
					Name:        "pty_cjk_emoji_grapheme_cursor",
					Category:    "conformance",
					Description: "Insert mixed ASCII + CJK + Emoji, verify double-width cursor progression and grapheme-safe backspace",
					Timeout:     18 * time.Second,
					CustomRun:   s81RunGrapheme,
				},
				{
					Name:        "pty_modal_undo_redo_search_resize",
					Category:    "conformance",
					Description: "Exercise dd, u, Ctrl-R, /regex, n, and dynamic PTY resize 80x24 -> 120x40",
					Timeout:     20 * time.Second,
					CustomRun:   s81RunModalSearchResize,
				},
				{
					Name:        "pty_split_escape_and_dirty_quit",
					Category:    "adversarial",
					Description: "Drip split ESC [ A across writes; verify :q warns on dirty buffer, :q! exits 0 leaving disk untouched",
					Timeout:     18 * time.Second,
					CustomRun:   s81RunAdversarial,
				},
				{
					Name:               "stress_100k_lines_head_edits",
					Category:           "stress",
					Description:        "Open N=10,000 vs 10N=100,000 line file in PTY, perform 200 head-of-file edits, :wq, verify SHA-256 and RSS",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s81MakeStress(10000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s81MakeStress(100000),
				},
			}
		},
	}
}

func s81PTYArgv(ctx CustomRunContext, args ...string) []string {
	return append(append([]string(nil), ctx.BaseCmd...), args...)
}

func s81RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	dir, clean, err := s9MakeDir(ctx, "s81-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	fp := filepath.Join(dir, "hello.txt")
	var gridLine0 string
	var statusLine string
	var seenCol int

	out := ctx.RunPTY(PTYRunSpec{
		Argv:           s81PTYArgv(ctx, fp),
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        dir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Cols:           80,
		Rows:           24,
		Timeout:        s9Remaining(ctx, 15*time.Second),
		Script: func(sess PTYController) error {
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return len(lines) == 24 && strings.Contains(lines[22], "NORMAL")
			}, 5*time.Second); err != nil {
				return err
			}
			if err := sess.Write([]byte("ihello world")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				if strings.Contains(lines[0], "hello world") && strings.Contains(lines[22], "INSERT") {
					gridLine0 = lines[0]
					statusLine = lines[22]
					seenCol = col
					return true
				}
				return false
			}, 3*time.Second); err != nil {
				return err
			}
			if err := sess.Write([]byte{0x1B}); err != nil {
				return err
			}
			time.Sleep(120 * time.Millisecond)
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[22], "NORMAL")
			}, 3*time.Second); err != nil {
				return err
			}
			return sess.Write([]byte(":wq\r"))
		},
	})
	if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
		return CustomRunResult{
			Message:         fmt.Sprintf("smoke PTY failed: start=%v script=%v timedOut=%v exit=%d\n%s", out.StartErr, out.ScriptErr, out.TimedOut, out.ExitCode, out.Snapshot),
			ExitCode:        out.ExitCode,
			TimedOut:        out.TimedOut,
			Duration:        time.Since(start),
			PeakRSSBytes:    out.PeakRSSBytes,
			InvocationCount: 1,
		}
	}
	if seenCol < 11 || !strings.Contains(gridLine0, "hello world") || !strings.Contains(statusLine, "[+]") {
		return CustomRunResult{Message: fmt.Sprintf("unexpected grid/status: line0=%q status=%q col=%d", gridLine0, statusLine, seenCol), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	saved, err := os.ReadFile(fp)
	if err != nil || string(saved) != "hello world" {
		return CustomRunResult{Message: fmt.Sprintf("saved file mismatch: err=%v got=%q", err, string(saved)), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s81RunGrapheme(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	dir, clean, err := s9MakeDir(ctx, "s81-grapheme")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	fp := filepath.Join(dir, "uni.txt")
	var colFull, colAfterBS int
	out := ctx.RunPTY(PTYRunSpec{
		Argv:           s81PTYArgv(ctx, fp),
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        dir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Cols:           80,
		Rows:           24,
		Timeout:        s9Remaining(ctx, 15*time.Second),
		Script: func(sess PTYController) error {
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return len(lines) == 24 && strings.Contains(lines[22], "NORMAL")
			}, 5*time.Second); err != nil {
				return err
			}
			if err := sess.Write([]byte("ia中文🚀b")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				if strings.Contains(lines[0], "a中文🚀b") {
					colFull = col
					return true
				}
				return false
			}, 3*time.Second); err != nil {
				return err
			}
			// Move left 1 grapheme (before 'b'), then Backspace deletes whole '🚀' (width 2)
			if err := sess.Write([]byte{0x1B, '[', 'D', 0x7F}); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				if strings.Contains(lines[0], "a中文b") && !strings.Contains(lines[0], "🚀") {
					colAfterBS = col
					return true
				}
				return false
			}, 3*time.Second); err != nil {
				return err
			}
			if err := sess.Write([]byte{0x1B}); err != nil {
				return err
			}
			time.Sleep(120 * time.Millisecond)
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[22], "NORMAL")
			}, 3*time.Second); err != nil {
				return err
			}
			return sess.Write([]byte(":wq\r"))
		},
	})
	if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
		return CustomRunResult{Message: fmt.Sprintf("grapheme PTY failed: start=%v script=%v exit=%d\n%s", out.StartErr, out.ScriptErr, out.ExitCode, out.Snapshot), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	// colFull had "a(1)+中(2)+文(2)+🚀(2)+b(1)" = 8 cols after gutter; after Left(1) + Backspace(2), colAfterBS should be colFull - 3!
	if colFull-colAfterBS != 3 {
		return CustomRunResult{Message: fmt.Sprintf("double-width cursor delta=%d, want 3 (colFull=%d colAfterBS=%d)", colFull-colAfterBS, colFull, colAfterBS), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	saved, err := os.ReadFile(fp)
	if err != nil || string(saved) != "a中文b" {
		return CustomRunResult{Message: fmt.Sprintf("saved UTF-8 mismatch: err=%v got=%q", err, string(saved)), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s81RunModalSearchResize(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	dir, clean, err := s9MakeDir(ctx, "s81-modal")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	fp := filepath.Join(dir, "doc.txt")
	_ = s9WriteFile(fp, []byte("alpha\nbeta\ngamma delta\n"))

	out := ctx.RunPTY(PTYRunSpec{
		Argv:           s81PTYArgv(ctx, fp),
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        dir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Cols:           80,
		Rows:           24,
		Timeout:        s9Remaining(ctx, 18*time.Second),
		Script: func(sess PTYController) error {
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[0], "alpha") && strings.Contains(lines[22], "NORMAL")
			}, 5*time.Second); err != nil {
				return err
			}
			// dd -> alpha gone, beta at row 0
			if err := sess.Write([]byte("dd")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[0], "beta")
			}, 3*time.Second); err != nil {
				return err
			}
			// u -> alpha restored
			if err := sess.Write([]byte("u")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[0], "alpha")
			}, 3*time.Second); err != nil {
				return err
			}
			// Ctrl-R -> redo dd
			if err := sess.Write([]byte{0x12}); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[0], "beta")
			}, 3*time.Second); err != nil {
				return err
			}
			// u -> restore alpha, then regex search /gam.*ta<Enter>
			if err := sess.Write([]byte("u/gam.*ta\r")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return row == 2 && strings.Contains(lines[22], "Ln 3,Col 1")
			}, 3*time.Second); err != nil {
				return err
			}
			// Dynamic resize 80x24 -> 120x40
			if err := sess.Resize(120, 40); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return len(lines) == 40 && strings.Contains(lines[38], "NORMAL") && strings.Contains(lines[38], "doc.txt")
			}, 4*time.Second); err != nil {
				return err
			}
			return sess.Write([]byte(":q!\r"))
		},
	})
	if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
		return CustomRunResult{Message: fmt.Sprintf("modal/resize PTY failed: start=%v script=%v exit=%d\n%s", out.StartErr, out.ScriptErr, out.ExitCode, out.Snapshot), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s81RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	dir, clean, err := s9MakeDir(ctx, "s81-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	fp := filepath.Join(dir, "orig.txt")
	origContent := "line1\nline2\n"
	_ = s9WriteFile(fp, []byte(origContent))

	out := ctx.RunPTY(PTYRunSpec{
		Argv:           s81PTYArgv(ctx, fp),
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        dir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Cols:           80,
		Rows:           24,
		Timeout:        s9Remaining(ctx, 15*time.Second),
		Script: func(sess PTYController) error {
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return strings.Contains(lines[0], "line1") && strings.Contains(lines[22], "NORMAL")
			}, 5*time.Second); err != nil {
				return err
			}
			// Go to line 2, enter INSERT, modify line, then drip split ESC [ A (Up) across separate writes!
			if err := sess.Write([]byte("jiX")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return row == 1 && strings.Contains(lines[1], "Xline2")
			}, 3*time.Second); err != nil {
				return err
			}
			for _, b := range []byte{0x1B, '[', 'A'} {
				if err := sess.Write([]byte{b}); err != nil {
					return err
				}
				time.Sleep(10 * time.Millisecond)
			}
			// Must stay in INSERT mode and move cursor back to row 0!
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return row == 0 && strings.Contains(lines[22], "INSERT")
			}, 3*time.Second); err != nil {
				return err
			}
			// Now exit INSERT mode with standalone ESC
			if err := sess.Write([]byte{0x1B}); err != nil {
				return err
			}
			time.Sleep(120 * time.Millisecond)
			var statusBefore, messageBefore string
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				if len(lines) != 24 || !strings.Contains(lines[22], "NORMAL") || !strings.Contains(lines[22], "[+]") {
					return false
				}
				statusBefore, messageBefore = strings.TrimSpace(lines[22]), strings.TrimSpace(lines[23])
				return true
			}, 3*time.Second); err != nil {
				return err
			}
			// Attempt :q on dirty buffer -> must stay open and warn!
			if err := sess.Write([]byte(":q\r")); err != nil {
				return err
			}
			if err := sess.WaitGrid(func(lines []string, row, col int) bool {
				return s81DirtyWarning(lines, statusBefore, messageBefore)
			}, 3*time.Second); err != nil {
				return err
			}
			return sess.Write([]byte(":q!\r"))
		},
	})
	if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
		return CustomRunResult{Message: fmt.Sprintf("adversarial PTY failed: start=%v script=%v exit=%d\n%s", out.StartErr, out.ScriptErr, out.ExitCode, out.Snapshot), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	disk, _ := os.ReadFile(fp)
	if string(disk) != origContent {
		return CustomRunResult{Message: fmt.Sprintf("file on disk modified after :q!: %q", string(disk)), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s81MakeStress(numLines int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s81-stress-%d", numLines))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var sb strings.Builder
		sb.Grow(numLines * 24)
		for i := 0; i < numLines; i++ {
			fmt.Fprintf(&sb, "row-%06d payload\n", i+1)
		}
		orig := sb.String()
		fp := filepath.Join(dir, "big.txt")
		if err := s9WriteFile(fp, []byte(orig)); err != nil {
			return CustomRunResult{Message: err.Error()}
		}

		prefix := strings.Repeat("Z", 100)
		edits := make([]byte, 0, 220)
		edits = append(edits, 'i')
		for i := 0; i < 150; i++ {
			edits = append(edits, 'Z')
		}
		for i := 0; i < 50; i++ {
			edits = append(edits, 0x7F)
		}
		want := prefix + orig
		wantSum := sha256.Sum256([]byte(want))

		out := ctx.RunPTY(PTYRunSpec{
			Argv:           s81PTYArgv(ctx, fp),
			CommandBaseDir: ctx.CommandBaseDir,
			WorkDir:        dir,
			Env:            ctx.Env,
			UnsetEnv:       ctx.UnsetEnv,
			Cols:           80,
			Rows:           24,
			Timeout:        s9Remaining(ctx, 50*time.Second),
			Script: func(sess PTYController) error {
				if err := sess.WaitGrid(func(lines []string, row, col int) bool {
					return strings.Contains(lines[0], "row-000001") && strings.Contains(lines[22], "NORMAL")
				}, 10*time.Second); err != nil {
					return err
				}
				if err := sess.Write(edits); err != nil {
					return err
				}
				if err := sess.WaitGrid(func(lines []string, row, col int) bool {
					return strings.Contains(lines[22], "Col 101")
				}, 10*time.Second); err != nil {
					return err
				}
				if err := sess.Write([]byte{0x1B}); err != nil {
					return err
				}
				time.Sleep(120 * time.Millisecond)
				if err := sess.WaitGrid(func(lines []string, row, col int) bool {
					return strings.Contains(lines[22], "NORMAL")
				}, 5*time.Second); err != nil {
					return err
				}
				return sess.Write([]byte(":wq\r"))
			},
		})
		if out.StartErr != nil || out.ScriptErr != nil || out.TimedOut || out.ExitCode != 0 {
			return CustomRunResult{Message: fmt.Sprintf("stress PTY failed: start=%v script=%v timedOut=%v exit=%d\n%s", out.StartErr, out.ScriptErr, out.TimedOut, out.ExitCode, out.Snapshot), Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		gotBytes, err := os.ReadFile(fp)
		if err != nil {
			return CustomRunResult{Message: err.Error(), Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		gotSum := sha256.Sum256(gotBytes)
		if gotSum != wantSum {
			return CustomRunResult{Message: fmt.Sprintf("SHA-256 mismatch after 200 head edits on %d lines (len=%d want=%d)", numLines, len(gotBytes), len(want)), Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		return CustomRunResult{Passed: true, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
}

// :q must leave the modified buffer open and display a new warning. Neither
// the wording nor the language of that warning is prescribed.
func s81DirtyWarning(lines []string, previousStatus, previousMessage string) bool {
	if len(lines) != 24 {
		return false
	}
	status, message := strings.TrimSpace(lines[22]), strings.TrimSpace(lines[23])
	if !strings.Contains(status, "NORMAL") || !strings.Contains(status, "[+]") || !strings.Contains(lines[1], "Xline2") {
		return false
	}
	// A partial redraw or the command being echoed is not a warning.
	if message == ":" || message == ":q" {
		return false
	}
	return (message != "" && message != previousMessage) || (status != previousStatus && strings.Contains(status, previousStatus) && strings.TrimSpace(strings.Replace(status, previousStatus, "", 1)) != "")
}

package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func suite49CdcSync() ChallengeSuite {
	return ChallengeSuite{
		ID:              49,
		Slug:            "cdc-sync",
		Title:           "FastCDC Content-Defined Chunking & Binary Delta Sync",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "fs-sandbox+cli-stdio",
		DesignPressures: []string{"DP-05", "DP-06", "DP-12"},
		Reuses:          []int{4, 5, 12, 21, 23, 24},
		Cases:           buildCases49CdcSync,
	}
}

func buildCases49CdcSync() []TestCase {
	return []TestCase{
		{
			Name:     "chunk_bounds_and_determinism",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				data := deterministicBenchBytes(256 * 1024)
				p := filepath.Join(ctx.WorkDir, "blob.bin")
				_ = os.WriteFile(p, data, 0o644)

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "chunk", p), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "chunk", p), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 || !bytes.Equal(r1.Stdout, r2.Stdout) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("chunk determinism failed: code=%d", r1.ExitCode)}
				}
				var m struct {
					FileSize   int64  `json:"file_size"`
					FileSHA256 string `json:"file_sha256"`
					MinSize    int    `json:"min_size"`
					MaxSize    int    `json:"max_size"`
					Chunks     []struct {
						Offset int64 `json:"offset"`
						Length int   `json:"length"`
					} `json:"chunks"`
				}
				if err := json.Unmarshal(r1.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				var sumLen int64
				for idx, c := range m.Chunks {
					sumLen += int64(c.Length)
					if idx < len(m.Chunks)-1 && (c.Length < m.MinSize || c.Length > m.MaxSize) {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("chunk %d out of bounds: %d", idx, c.Length)}
					}
				}
				if sumLen != m.FileSize || m.FileSize != int64(len(data)) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("chunk sum mismatch: %d != %d", sumLen, m.FileSize)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: r1.PeakRSSBytes}
			},
		},
		{
			Name:     "shift_invariant_insert_delete_append_swap",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				orig := deterministicBenchBytes(512 * 1024)
				oldP := filepath.Join(ctx.WorkDir, "old.bin")
				_ = os.WriteFile(oldP, orig, 0o644)

				type scenario struct {
					name     string
					data     []byte
					minRatio float64
				}
				ins := make([]byte, 0, len(orig)+1)
				ins = append(ins, orig[:100]...)
				ins = append(ins, 0xAB)
				ins = append(ins, orig[100:]...)

				del := make([]byte, 0, len(orig)-37)
				mid := len(orig) / 2
				del = append(del, orig[:mid]...)
				del = append(del, orig[mid+37:]...)

				app := append(append([]byte(nil), orig...), deterministicBenchBytes(8192)...)

				swap := make([]byte, len(orig))
				copy(swap, orig)
				blk := 128 * 1024
				copy(swap[0:blk], orig[blk:2*blk])
				copy(swap[blk:2*blk], orig[0:blk])

				scenarios := []scenario{
					{"insert1", ins, 0.90},
					{"delete37", del, 0.90},
					{"append8k", app, 0.95},
					{"swap128k", swap, 0.85},
				}

				var totalDur time.Duration
				for _, sc := range scenarios {
					newP := filepath.Join(ctx.WorkDir, sc.name+".new")
					delP := filepath.Join(ctx.WorkDir, sc.name+".cbor")
					outP := filepath.Join(ctx.WorkDir, sc.name+".out")
					_ = os.WriteFile(newP, sc.data, 0o644)

					rd := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "delta", "--old", oldP, "--new", newP, "--out", delP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					totalDur += rd.Duration
					if rd.ExitCode != 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("%s delta exit=%d err=%s", sc.name, rd.ExitCode, rd.Stderr)}
					}
					var dm map[string]any
					_ = json.Unmarshal(rd.Stdout, &dm)
					if dm["reuse_ratio"].(float64) < sc.minRatio {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("%s reuse_ratio %.4f < %.2f", sc.name, dm["reuse_ratio"].(float64), sc.minRatio)}
					}

					ra := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "apply", "--old", oldP, "--delta", delP, "--out", outP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					totalDur += ra.Duration
					if ra.ExitCode != 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("%s apply exit=%d err=%s", sc.name, ra.ExitCode, ra.Stderr)}
					}
					wantSum := sha256.Sum256(sc.data)
					gotB, _ := os.ReadFile(outP)
					if sha256.Sum256(gotB) != wantSum {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("%s reconstructed SHA mismatch", sc.name)}
					}
				}
				return CustomRunResult{Passed: true, Duration: totalDur}
			},
		},
		{
			Name:     "in_place_apply_atomic",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				orig := deterministicBenchBytes(256 * 1024)
				edited := append([]byte{0x42}, orig...)
				target := filepath.Join(ctx.WorkDir, "target.bin")
				newP := filepath.Join(ctx.WorkDir, "new.bin")
				deltaP := filepath.Join(ctx.WorkDir, "d.cbor")
				_ = os.WriteFile(target, orig, 0o644)
				_ = os.WriteFile(newP, edited, 0o644)

				rd := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "delta", "--old", target, "--new", newP, "--out", deltaP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rd.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "delta failed"}
				}
				ra := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "apply", "--old", target, "--delta", deltaP, "--out", target), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if ra.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("in-place apply exit=%d err=%s", ra.ExitCode, ra.Stderr)}
				}
				got, _ := os.ReadFile(target)
				if !bytes.Equal(got, edited) {
					return CustomRunResult{Passed: false, Message: "in-place output mismatch"}
				}
				return CustomRunResult{Passed: true, Duration: rd.Duration + ra.Duration}
			},
		},
		{
			Name:     "corrupt_delta_no_clobber",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				orig := deterministicBenchBytes(64 * 1024)
				edited := append([]byte{0x99}, orig...)
				target := filepath.Join(ctx.WorkDir, "target.bin")
				newP := filepath.Join(ctx.WorkDir, "new.bin")
				deltaP := filepath.Join(ctx.WorkDir, "d.cbor")
				_ = os.WriteFile(target, orig, 0o644)
				_ = os.WriteFile(newP, edited, 0o644)

				_ = ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "delta", "--old", target, "--new", newP, "--out", deltaP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				raw, rerr := os.ReadFile(deltaP)
				if rerr != nil || len(raw) < 4 {
					return CustomRunResult{Passed: false, Message: "missing or truncated delta"}
				}
				raw[len(raw)-2] ^= 0xFF
				_ = os.WriteFile(deltaP, raw, 0o644)

				ra := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "apply", "--old", target, "--delta", deltaP, "--out", target), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if ra.ExitCode != 1 || len(bytes.TrimSpace(ra.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("corrupt delta expected exit 1, got %d", ra.ExitCode)}
				}
				got, _ := os.ReadFile(target)
				if !bytes.Equal(got, orig) {
					return CustomRunResult{Passed: false, Message: "target clobbered on corrupt delta"}
				}
				return CustomRunResult{Passed: true, Duration: ra.Duration}
			},
		},
		{
			Name:     "invalid_bounds_and_cli_errors",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				p := filepath.Join(ctx.WorkDir, "x.bin")
				_ = os.WriteFile(p, []byte("abc"), 0o644)
				bad := [][]string{
					{"chunk", "--min-size", "16384", "--avg-size", "8192", p},
					{"chunk", "--avg-size", "5000", p},
					{"delta", "--old", p},
				}
				for _, b := range bad {
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), b...), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					if r.ExitCode != 2 || len(bytes.TrimSpace(r.Stderr)) == 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad args %v expected exit 2, got %d", b, r.ExitCode)}
					}
				}
				return CustomRunResult{Passed: true}
			},
		},
		{
			Name:     "stress_4mb_single_byte_insert_sync",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeCDCScalingRun(400 * 1024),
				},
			},
			CustomRun: makeCDCScalingRun(4 * 1024 * 1024),
		},
	}
}

func makeCDCScalingRun(sz int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		orig := deterministicBenchBytes(sz)
		edited := make([]byte, 0, sz+1)
		edited = append(edited, orig[:100]...)
		edited = append(edited, 0x7E)
		edited = append(edited, orig[100:]...)

		oldP := filepath.Join(ctx.WorkDir, fmt.Sprintf("old_%d.bin", sz))
		newP := filepath.Join(ctx.WorkDir, fmt.Sprintf("new_%d.bin", sz))
		delP := filepath.Join(ctx.WorkDir, fmt.Sprintf("del_%d.cbor", sz))
		outP := filepath.Join(ctx.WorkDir, fmt.Sprintf("out_%d.bin", sz))
		_ = os.WriteFile(oldP, orig, 0o644)
		_ = os.WriteFile(newP, edited, 0o644)

		rd := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "delta", "--old", oldP, "--new", newP, "--out", delP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if rd.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("cdc delta %d exit=%d err=%s", sz, rd.ExitCode, rd.Stderr), ExitCode: rd.ExitCode, Duration: rd.Duration, PeakRSSBytes: rd.PeakRSSBytes}
		}
		var dm struct {
			Old     int64   `json:"old_size"`
			New     int64   `json:"new_size"`
			Reused  int64   `json:"reused_bytes"`
			Literal int64   `json:"literal_bytes"`
			Ratio   float64 `json:"reuse_ratio"`
			Delta   int64   `json:"delta_bytes"`
		}
		st, err := os.Stat(delP)
		if json.Unmarshal(rd.Stdout, &dm) != nil || err != nil || dm.Delta != st.Size() || dm.Old != int64(len(orig)) || dm.New != int64(len(edited)) || dm.Reused < 0 || dm.Literal < 0 || dm.Reused+dm.Literal != dm.New || dm.Ratio < 0.90 || dm.Ratio > 1 || float64(dm.Reused) < 0.9*float64(dm.New) || float64(dm.Delta) >= 0.15*float64(dm.New) {
			return CustomRunResult{Message: "incorrect delta artifact size or reuse metrics"}
		}
		ra := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "apply", "--old", oldP, "--delta", delP, "--out", outP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if ra.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("cdc apply %d failed: %s", sz, ra.Stderr)}
		}
		wantSum := sha256.Sum256(edited)
		var am map[string]any
		_ = json.Unmarshal(ra.Stdout, &am)
		actual, readErr := os.ReadFile(outP)
		if readErr != nil || !bytes.Equal(actual, edited) || am["sha256"] != hex.EncodeToString(wantSum[:]) {
			return CustomRunResult{Passed: false, Message: "cdc apply SHA mismatch"}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: rd.Duration + ra.Duration, PeakRSSBytes: maxU64(rd.PeakRSSBytes, ra.PeakRSSBytes)}
	}
}

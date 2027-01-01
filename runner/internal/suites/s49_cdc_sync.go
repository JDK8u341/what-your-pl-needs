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
				if r1.ExitCode != 0 || r2.ExitCode != 0 || !bytes.Equal(r1.Stdout, r2.Stdout) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("chunk determinism failed: code=%d", r1.ExitCode)}
				}
				var m struct {
					FileSize   int64  `json:"file_size"`
					FileSHA256 string `json:"file_sha256"`
					AvgSize    int    `json:"avg_size"`
					MinSize    int    `json:"min_size"`
					MaxSize    int    `json:"max_size"`
					Chunks     []struct {
						SHA    string `json:"sha256"`
						Offset int64  `json:"offset"`
						Length int    `json:"length"`
					} `json:"chunks"`
				}
				if err := json.Unmarshal(r1.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				if m.FileSHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || m.FileSize != int64(len(data)) || m.MinSize != 2048 || m.AvgSize != 8192 || m.MaxSize != 32768 {
					return CustomRunResult{Message: "incorrect chunk header, input SHA or defaults"}
				}
				var off int64
				for i, c := range m.Chunks {
					if c.Offset != off || c.Length <= 0 || c.Length > m.MaxSize || i+1 < len(m.Chunks) && c.Length < m.MinSize || int64(c.Length) > int64(len(data))-off {
						return CustomRunResult{Message: fmt.Sprintf("noncontiguous or out-of-bounds chunk %d", i)}
					}
					end := off + int64(c.Length)
					if c.SHA != fmt.Sprintf("%x", sha256.Sum256(data[off:end])) {
						return CustomRunResult{Message: fmt.Sprintf("incorrect digest for chunk %d", i)}
					}
					off = end
				}
				if off != int64(len(data)) {
					return CustomRunResult{Message: "chunk list does not cover whole file"}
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
					ratio, ok := dm["reuse_ratio"].(float64)
					if !ok || ratio < sc.minRatio || ratio > 1 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("%s reuse_ratio %.4f < %.2f", sc.name, ratio, sc.minRatio)}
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
				// Interop fixture independent of the candidate's CBOR writer. A byte
				// near the end of an arbitrary CBOR map need not be either a
				// copy offset or a literal. Change the *specified operands*.
				orig := []byte("abcdef")
				target := filepath.Join(ctx.WorkDir, "target.bin")
				delta := filepath.Join(ctx.WorkDir, "fixture.cbor")
				base := filepath.Join(ctx.WorkDir, "base.bin")
				if err := os.WriteFile(base, orig, 0644); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				var metrics CustomRunResult
				for _, v := range []struct {
					offset, payload byte
					good            bool
				}{{1, '!', true}, {2, '!', false}, {1, '?', false}} {
					if err := os.WriteFile(target, orig, 0644); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
					if err := os.WriteFile(delta, fixtureCDCWireDelta(v.offset, v.payload), 0644); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "apply", "--old", base, "--delta", delta, "--out", target), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					body, err := os.ReadFile(target)
					if err != nil {
						return CustomRunResult{Message: err.Error()}
					}
					if v.good {
						if r.ExitCode != 0 || string(body) != "bc!" {
							return CustomRunResult{Message: "could not apply independent valid CBOR delta"}
						}
					} else if r.ExitCode != 1 || len(bytes.TrimSpace(r.Stderr)) == 0 || !bytes.Equal(body, orig) {
						return CustomRunResult{Message: "mismatched literal/copy clobbered output or was accepted"}
					}
					metrics.InvocationCount++
					metrics.Duration += r.Duration
					metrics.PeakRSSBytes = maxU64(metrics.PeakRSSBytes, r.PeakRSSBytes)
				}
				metrics.Passed = true
				return metrics
			},
		},
		{
			Name: "dedup_stats_without_delta", Category: CategoryConformance, Sandbox: true, Timeout: 10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				body := deterministicBenchBytes(100_000)
				p := filepath.Join(ctx.WorkDir, "sample.bin")
				if err := os.WriteFile(p, body, 0644); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "dedup-stats", "--old", p, "--new", p), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				var m map[string]any
				if r.ExitCode != 0 || json.Unmarshal(r.Stdout, &m) != nil {
					return CustomRunResult{Message: "dedup-stats failed"}
				}
				for _, k := range []string{"new_size", "old_size", "reused_bytes"} {
					if m[k] != float64(len(body)) {
						return CustomRunResult{Message: "incorrect " + k + " for identical files"}
					}
				}
				delta, hasDelta := m["delta_bytes"].(float64)
				if m["literal_bytes"] != float64(0) || m["reuse_ratio"] != float64(1) || !hasDelta || delta < 0 {
					return CustomRunResult{Message: "incorrect identical-file reuse report"}
				}
				return CustomRunResult{Passed: true, Duration: r.Duration, PeakRSSBytes: r.PeakRSSBytes}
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
					SmallCustomRun: makeCDCScalingRun(400_000),
				},
			},
			CustomRun: makeCDCScalingRun(4_000_000),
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
		if readErr != nil || !bytes.Equal(actual, edited) || am["ok"] != true || am["size"] != float64(len(edited)) || am["sha256"] != hex.EncodeToString(wantSum[:]) {
			return CustomRunResult{Passed: false, Message: "cdc apply SHA mismatch"}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, InvocationCount: 2, Duration: rd.Duration + ra.Duration, PeakRSSBytes: maxU64(rd.PeakRSSBytes, ra.PeakRSSBytes)}
	}
}

// CBOR {v:1, new_size:3, new_sha256:SHA256("bc!"), ops:[[0,offset,2],[1,bytes(payload)]]}
// Both copy offsets used by the fixture are in range; integrity, not an access
// violation, distinguishes the good and bad outputs.
func fixtureCDCWireDelta(offset, payload byte) []byte {
	sum := sha256.Sum256([]byte("bc!"))
	b := []byte("\xa4\x61v\x01\x68new_size\x03\x6anew_sha256\x58\x20")
	b = append(b, sum[:]...)
	b = append(b, []byte("\x63ops\x82\x83\x00")...)
	return append(b, offset, 0x02, 0x82, 0x01, 0x41, payload)
}

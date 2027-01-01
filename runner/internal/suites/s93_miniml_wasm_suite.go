package suites

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// s93ValidateWasmBinary is a self-contained pure-Go Wasm 1.0 binary validator (magic, version, canonical ULEB128 sections, max_pages <= 64).
func s93ValidateWasmBinary(data []byte) error {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}) {
		return fmt.Errorf("invalid wasm 1.0 magic/version")
	}
	readU32 := func(pos *int) (uint32, error) {
		var val uint32
		var shift uint
		start := *pos
		for {
			if *pos >= len(data) || *pos-start >= 5 {
				return 0, fmt.Errorf("truncated/overlong uleb128 at %d", start)
			}
			b := data[*pos]
			*pos++
			if b < 0x80 && *pos-start > 1 && b == 0 {
				return 0, fmt.Errorf("overlong uleb128 at %d", start)
			}
			val |= uint32(b&0x7f) << shift
			if (b & 0x80) == 0 {
				return val, nil
			}
			shift += 7
		}
	}

	pos := 8
	lastNonCustom := byte(0)
	funcCount := -1
	codeCount := -1
	for pos < len(data) {
		secID := data[pos]
		pos++
		if secID > 11 {
			return fmt.Errorf("invalid wasm section id %d", secID)
		}
		if secID != 0 {
			if secID <= lastNonCustom {
				return fmt.Errorf("out-of-order wasm section %d after %d", secID, lastNonCustom)
			}
			lastNonCustom = secID
		}
		secLen, err := readU32(&pos)
		if err != nil {
			return err
		}
		if pos+int(secLen) > len(data) {
			return fmt.Errorf("section %d overflows binary length", secID)
		}
		secEnd := pos + int(secLen)
		sp := pos
		switch secID {
		case 3:
			cnt, err := readU32(&sp)
			if err != nil {
				return err
			}
			funcCount = int(cnt)
		case 5:
			cnt, err := readU32(&sp)
			if err != nil {
				return err
			}
			for i := 0; i < int(cnt); i++ {
				if sp >= secEnd {
					return fmt.Errorf("truncated memory section")
				}
				flags := data[sp]
				sp++
				minPages, err := readU32(&sp)
				if err != nil {
					return err
				}
				if minPages > 64 {
					return fmt.Errorf("memory min_pages=%d exceeds 4MiB (64 pages)", minPages)
				}
				if flags&0x01 != 0 {
					maxPages, err := readU32(&sp)
					if err != nil {
						return err
					}
					if maxPages > 64 {
						return fmt.Errorf("memory max_pages=%d exceeds 4MiB (64 pages)", maxPages)
					}
				}
			}
		case 10:
			cnt, err := readU32(&sp)
			if err != nil {
				return err
			}
			codeCount = int(cnt)
			for i := 0; i < int(cnt); i++ {
				bLen, err := readU32(&sp)
				if err != nil {
					return err
				}
				if sp+int(bLen) > secEnd || bLen == 0 {
					return fmt.Errorf("invalid code body %d bounds", i)
				}
				if data[sp+int(bLen)-1] != 0x0b {
					return fmt.Errorf("code body %d missing end opcode 0x0b", i)
				}
				sp += int(bLen)
			}
			if sp != secEnd {
				return fmt.Errorf("trailing bytes in code section")
			}
		}
		pos = secEnd
	}
	if funcCount != codeCount {
		return fmt.Errorf("func section count %d != code section count %d", funcCount, codeCount)
	}
	_ = binary.LittleEndian
	return nil
}

func s93GCStressSource(n int) string {
	return fmt.Sprintf(`type box = Box of (int * int * int * int * int * int * int) | Empty
let rec loop i acc =
  if i <= 0 then acc
  else
    let f = fun x -> Box (x + 1, x + 2, x + 3, x + 4, x + 5, x + 6, i + 7) in
    let step = match f i with
      | Box (a, _, _, _, _, _, b) -> (b - a) - 5
      | Empty -> 0
    in
    loop (i - 1) (acc + step)
let main = loop %d 0
`, n)
}

func s93MakeStress(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s93-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		mlPath := filepath.Join(dir, "gc_stress.ml")
		wasmPath := filepath.Join(dir, "gc_stress.wasm")
		_ = s8WriteFile(mlPath, []byte(s93GCStressSource(n)))

		cOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 30*time.Second), "compile", "-O1", "--out", wasmPath, mlPath)
		if cOut.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("compile exit=%d", cOut.ExitCode), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
		}
		if wb, rerr := os.ReadFile(wasmPath); rerr != nil {
			return s8Fail(rerr.Error(), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
		} else if verr := s93ValidateWasmBinary(wb); verr != nil {
			return s8Fail("wasm validation failed: "+verr.Error(), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
		}
		rOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "run", "-O1", mlPath)
		peak := s7MaxU64(cOut.PeakRSSBytes, rOut.PeakRSSBytes)
		dur := cOut.Duration + rOut.Duration
		want := fmt.Sprintf("%d", n)
		if rOut.ExitCode != 0 || !strings.Contains(string(rOut.Stdout), want) {
			return s8Fail(fmt.Sprintf("gc stress expected %s, got exit=%d stdout=%q", want, rOut.ExitCode, string(rOut.Stdout)), 2, peak, dur, rOut)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
	}
}

func s93Cases() []TestCase {
	return []TestCase{
		{
			Name:        "miniml_wasm_closures_and_adt",
			Category:    CategorySmoke,
			Description: "Compile higher-order closures + ADT pattern matching to valid Wasm 1.0 binary and execute",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s93-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				src := `type tree = Leaf of int | Node of tree * tree
let rec sum t =
  match t with
  | Leaf x -> x
  | Node (l, r) -> (sum l) + (sum r)
let make_adder k = fun x -> x + k
let add10 = make_adder 10
let t = Node (Leaf (add10 5), Node (Leaf 20, Leaf 20))
let main = sum t
`
				mlPath := filepath.Join(dir, "adt.ml")
				wasmPath := filepath.Join(dir, "adt.wasm")
				_ = s8WriteFile(mlPath, []byte(src))
				cOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "compile", "-O1", "--out", wasmPath, mlPath)
				if cOut.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("compile failed exit=%d", cOut.ExitCode), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
				}
				wb, rerr := os.ReadFile(wasmPath)
				if rerr != nil {
					return s8Fail(rerr.Error(), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
				}
				if err := s93ValidateWasmBinary(wb); err != nil {
					return s8Fail(fmt.Sprintf("wasm validator failed: %v", err), 1, cOut.PeakRSSBytes, cOut.Duration, cOut)
				}
				rOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "-O1", mlPath)
				peak := s7MaxU64(cOut.PeakRSSBytes, rOut.PeakRSSBytes)
				dur := cOut.Duration + rOut.Duration
				if rOut.ExitCode != 0 || !strings.Contains(string(rOut.Stdout), "55") {
					return s8Fail(fmt.Sprintf("expected 55, got exit=%d stdout=%q", rOut.ExitCode, string(rOut.Stdout)), 2, peak, dur, rOut)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "miniml_wasm_o0_vs_o1_and_tco",
			Category:    CategoryConformance,
			Description: "Verify -O1 produces smaller code than -O0 and tail recursion sum_to 200000 executes in constant stack",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s93-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				src := `let c1 = (1 + 2) * (3 + 4) + (10 - 2)
let c2 = if true then c1 + 100 else 999999
let rec sum_to n acc =
  if n <= 0 then acc else sum_to (n - 1) (acc + 1)
let main = (sum_to 200000 0) + (c2 - 129)
`
				mlPath := filepath.Join(dir, "tco.ml")
				w0Path := filepath.Join(dir, "o0.wasm")
				w1Path := filepath.Join(dir, "o1.wasm")
				_ = s8WriteFile(mlPath, []byte(src))

				o0 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "compile", "-O0", "--out", w0Path, mlPath)
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "compile", "-O1", "--out", w1Path, mlPath)
				if o0.ExitCode != 0 || o1.ExitCode != 0 {
					return s8Fail("compile failed", 2, s7MaxU64(o0.PeakRSSBytes, o1.PeakRSSBytes), o0.Duration+o1.Duration, o1)
				}
				b0, e0 := os.ReadFile(w0Path)
				b1, e1 := os.ReadFile(w1Path)
				if e0 != nil || e1 != nil {
					return s8Fail("failed reading compiled wasm", 2, o1.PeakRSSBytes, o1.Duration, o1)
				}
				if err := s93ValidateWasmBinary(b1); err != nil {
					return s8Fail(err.Error(), 2, o1.PeakRSSBytes, o1.Duration, o1)
				}
				if len(b1) >= len(b0) {
					return s8Fail(fmt.Sprintf("expected -O1 size (%d) < -O0 size (%d)", len(b1), len(b0)), 2, o1.PeakRSSBytes, o1.Duration, o1)
				}
				rOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), "run", "-O1", mlPath)
				peak := s7MaxU64(s7MaxU64(o0.PeakRSSBytes, o1.PeakRSSBytes), rOut.PeakRSSBytes)
				dur := o0.Duration + o1.Duration + rOut.Duration
				if rOut.ExitCode != 0 || !strings.Contains(string(rOut.Stdout), "200000") {
					return s8Fail(fmt.Sprintf("TCO expected 200000, got exit=%d out=%q", rOut.ExitCode, string(rOut.Stdout)), 3, peak, dur, rOut)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "miniml_wasm_4mib_mark_sweep_gc",
			Category:    CategoryAdversarial,
			Description: "Allocate 100,000 short-lived closures and ADT nodes inside 4 MiB linear memory with Mark-Sweep GC",
			Timeout:     30 * time.Second,
			CustomRun:   s93MakeStress(100_000),
		},
		{
			Name:        "stress_miniml_wasm_100k_gc",
			Category:    CategoryStress,
			Description: "100,000 vs 10,000 GC-reclaimed allocations in 4 MiB Wasm linear memory",
			Timeout:     45 * time.Second,
			CustomRun:   s93MakeStress(100_000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s93MakeStress(10_000),
					MaxRatio:       25.0,
				},
			},
		},
	}
}

package suites

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The offline oracle checks the binary envelope, code/body boundaries,
// declared memory cap, and exact exported numeric entry ABI. This is not a
// claim that these checks alone implement the full Wasm type validator.
type s93Reader struct {
	b []byte
	p int
}

func (r *s93Reader) u() (uint32, error) {
	var n uint32
	for i := 0; i < 5; i++ {
		if r.p >= len(r.b) {
			return 0, fmt.Errorf("truncated Wasm u32")
		}
		x := r.b[r.p]
		r.p++
		if i == 4 && x&0xf0 != 0 {
			return 0, fmt.Errorf("invalid u32 padding/length")
		}
		n |= uint32(x&127) << uint(7*i)
		if x&128 == 0 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("invalid Wasm u32")
}
func (r *s93Reader) take(n uint32) ([]byte, error) {
	if uint64(n) > uint64(len(r.b)-r.p) {
		return nil, fmt.Errorf("Wasm section/vector exceeds available bytes")
	}
	v := r.b[r.p : r.p+int(n)]
	r.p += int(n)
	return v, nil
}
func (r *s93Reader) vec() ([]byte, error) {
	n, e := r.u()
	if e != nil {
		return nil, e
	}
	return r.take(n)
}
func (r *s93Reader) octet() (byte, error) {
	b, e := r.take(1)
	if e != nil {
		return 0, e
	}
	return b[0], nil
}
func (r *s93Reader) limits(memory bool) error {
	flag, e := r.octet()
	if e != nil || flag > 1 {
		return fmt.Errorf("invalid limits")
	}
	min, e := r.u()
	if e != nil {
		return e
	}
	if flag == 0 {
		if memory {
			return fmt.Errorf("declared memory lacks the required 64-page upper bound")
		}
		return nil
	}
	max, e := r.u()
	if e != nil || max < min || memory && max > 64 {
		return fmt.Errorf("invalid min/max (%d,%d) or 64-page (4 MiB) limit", min, max)
	}
	return nil
}
func s93WasmCodeSize(data []byte) (int, error) {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0, 97, 115, 109, 1, 0, 0, 0}) {
		return 0, fmt.Errorf("invalid Wasm magic/version")
	}
	type sig struct{ params, results []byte }
	var types []sig
	var funcs []uint32
	var last byte
	var nDef, nBodies int
	entry := -1
	codesize := -1
	mainSeen := false
	r := s93Reader{b: data, p: 8}
	for r.p < len(r.b) {
		id, e := r.octet()
		if e != nil {
			return 0, e
		}
		if id > 11 || id != 0 && id <= last {
			return 0, fmt.Errorf("out-of-order/invalid section %d", id)
		}
		if id != 0 {
			last = id
		}
		section, e := r.vec()
		if e != nil {
			return 0, e
		}
		sr := s93Reader{b: section}
		switch id {
		case 1, 2, 3, 5, 7, 10:
		default:
			continue
		}
		count, e := sr.u()
		if e != nil || uint64(count) > uint64(len(section)) {
			return 0, fmt.Errorf("invalid section %d count", id)
		}
		for i := uint32(0); i < count; i++ {
			switch id {
			case 1:
				f, e := sr.octet()
				if e != nil || f != 0x60 {
					return 0, fmt.Errorf("invalid function type")
				}
				par, e := sr.vec()
				if e != nil {
					return 0, e
				}
				ret, e := sr.vec()
				if e != nil {
					return 0, e
				}
				types = append(types, sig{par, ret})
			case 2:
				if _, e = sr.vec(); e != nil {
					return 0, e
				}
				if _, e = sr.vec(); e != nil {
					return 0, e
				}
				k, e := sr.octet()
				if e != nil {
					return 0, e
				}
				switch k {
				case 0:
					t, e := sr.u()
					if e != nil {
						return 0, e
					}
					funcs = append(funcs, t)
				case 1:
					if _, e = sr.octet(); e != nil {
						return 0, e
					}
					if e = sr.limits(false); e != nil {
						return 0, e
					}
				case 2:
					if e = sr.limits(true); e != nil {
						return 0, e
					}
				case 3:
					if _, e = sr.take(2); e != nil {
						return 0, e
					}
				default:
					return 0, fmt.Errorf("invalid import kind")
				}
			case 3:
				t, e := sr.u()
				if e != nil {
					return 0, e
				}
				funcs = append(funcs, t)
				nDef++
			case 5:
				if e = sr.limits(true); e != nil {
					return 0, e
				}
			case 7:
				name, e := sr.vec()
				if e != nil {
					return 0, e
				}
				k, e := sr.octet()
				if e != nil {
					return 0, e
				}
				idx, e := sr.u()
				if e != nil {
					return 0, e
				}
				if string(name) == "main" {
					if k != 0 || mainSeen {
						return 0, fmt.Errorf("invalid/duplicate main export")
					}
					entry = int(idx)
					mainSeen = true
				}
			case 10:
				body, e := sr.vec()
				if e != nil || len(body) == 0 || body[len(body)-1] != 0x0b {
					return 0, fmt.Errorf("invalid function body %d boundary/end", i)
				}
				nBodies++
			}
		}
		if id == 10 {
			codesize = len(section)
		}
		if sr.p != len(section) {
			return 0, fmt.Errorf("trailing bytes in section %d", id)
		}
	}
	if nBodies != nDef || codesize < 0 || entry < 0 || entry >= len(funcs) || uint64(funcs[entry]) >= uint64(len(types)) {
		return 0, fmt.Errorf("missing/invalid numeric main or function/code counts")
	}
	t := types[funcs[entry]]
	if len(t.params) != 0 || !bytes.Equal(t.results, []byte{0x7e}) {
		return 0, fmt.Errorf("numeric main must have type () -> i64")
	}
	return codesize, nil
}
func s93ValidateWasmBinary(data []byte) error { _, e := s93WasmCodeSize(data); return e }

// Node is an optional independent ISA implementation, not a build dependency.
// Its process cost belongs to the oracle; never charge its RSS to the SUT.
func s93Independent(ctx CustomRunContext, dir, path, want string) (string, error) {
	node, e := exec.LookPath("node")
	if e != nil {
		return "Node unavailable: checked Wasm structure, declared memory and main ABI; emitted artifact not independently executed", nil
	}
	const code = `const fs=require('fs');(async()=>{const m=new WebAssembly.Module(fs.readFileSync(process.argv[1]));const i=await WebAssembly.instantiate(m,{wasi_snapshot_preview1:{fd_write:()=>{throw Error('unexpected fd_write in numeric program')},proc_exit:()=>{throw Error('unexpected proc_exit in numeric program')}}});const v=i.exports.main();if(typeof v!=='bigint'||v.toString()!==process.argv[2])throw Error('main returned '+String(v)+' instead of '+process.argv[2]);process.stdout.write('OK')})().catch(e=>{console.error(e.message);process.exitCode=1})`
	o := ctx.RunProcess([]string{node, "-e", code, path, want}, dir, nil, nil, s7CtxRemaining(ctx, 10*time.Second))
	if o.ExitCode != 0 || string(o.Stdout) != "OK" {
		return "", fmt.Errorf("independent WebAssembly execution failed: %s (exit %d)", o.Stderr, o.ExitCode)
	}
	return "Independently validated and executed emitted Wasm main in Node", nil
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
		if rOut.ExitCode != 0 || strings.TrimSpace(string(rOut.Stdout)) != want {
			return s8Fail(fmt.Sprintf("gc stress expected %s, got exit=%d stdout=%q", want, rOut.ExitCode, string(rOut.Stdout)), 2, peak, dur, rOut)
		}
		note, e := s93Independent(ctx, dir, wasmPath, want)
		if e != nil {
			return s8Fail(e.Error(), 2, peak, dur, rOut)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: note, Notes: []string{note}}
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
				if rOut.ExitCode != 0 || strings.TrimSpace(string(rOut.Stdout)) != "55" {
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
				z0, e0 := s93WasmCodeSize(b0)
				z1, e1 := s93WasmCodeSize(b1)
				if e0 != nil || e1 != nil {
					return s8Fail(fmt.Sprintf("invalid compiled artifact: O0=%v O1=%v", e0, e1), 2, s7MaxU64(o0.PeakRSSBytes, o1.PeakRSSBytes), o0.Duration+o1.Duration, o1)
				}
				if z1 >= z0 {
					return s8Fail(fmt.Sprintf("expected -O1 size (%d) < -O0 size (%d)", z1, z0), 2, o1.PeakRSSBytes, o1.Duration, o1)
				}
				rOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), "run", "-O1", mlPath)
				peak := s7MaxU64(s7MaxU64(o0.PeakRSSBytes, o1.PeakRSSBytes), rOut.PeakRSSBytes)
				dur := o0.Duration + o1.Duration + rOut.Duration
				if rOut.ExitCode != 0 || strings.TrimSpace(string(rOut.Stdout)) != "200000" {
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
			Name:        "stress_4mb_gc_100k_objects",
			Category:    CategoryStress,
			Description: "100,000 vs 10,000 GC-reclaimed allocations in 4 MiB Wasm linear memory",
			Timeout:     60 * time.Second,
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

package suites

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s91EncodeU32(v uint32) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			break
		}
	}
	return out
}

func s91EncodeS32(v int32) []byte {
	var out []byte
	more := true
	for more {
		b := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && (b&0x40) == 0) || (v == -1 && (b&0x40) != 0) {
			more = false
		} else {
			b |= 0x80
		}
		out = append(out, b)
	}
	return out
}

func s91Section(id byte, body []byte) []byte {
	out := []byte{id}
	out = append(out, s91EncodeU32(uint32(len(body)))...)
	return append(out, body...)
}

func s91WasiHelloWasm() []byte {
	// Polymorphic unreachable/br + WASI fd_write("hello wasm\n") + proc_exit(0)
	var m []byte
	m = append(m, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	// Type section:
	// 0: (i32, i32, i32, i32) -> i32 (fd_write)
	// 1: (i32) -> () (proc_exit)
	// 2: () -> () (_start)
	// 3: () -> i32 (poly)
	typeSec := []byte{
		4,
		0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f,
		0x60, 1, 0x7f, 0,
		0x60, 0, 0,
		0x60, 0, 1, 0x7f,
	}
	m = append(m, s91Section(1, typeSec)...)
	// Import section: wasi_snapshot_preview1.fd_write (func 0), proc_exit (func 1)
	imp := []byte{2}
	imp = append(imp, byte(len("wasi_snapshot_preview1")))
	imp = append(imp, []byte("wasi_snapshot_preview1")...)
	imp = append(imp, byte(len("fd_write")))
	imp = append(imp, []byte("fd_write")...)
	imp = append(imp, 0x00, 0x00)
	imp = append(imp, byte(len("wasi_snapshot_preview1")))
	imp = append(imp, []byte("wasi_snapshot_preview1")...)
	imp = append(imp, byte(len("proc_exit")))
	imp = append(imp, []byte("proc_exit")...)
	imp = append(imp, 0x00, 0x01)
	m = append(m, s91Section(2, imp)...)
	// Function section: func 2 -> type 2 (_start), func 3 -> type 3 (poly)
	m = append(m, s91Section(3, []byte{2, 2, 3})...)
	// Memory section: 1 page min=1
	m = append(m, s91Section(5, []byte{1, 0x00, 0x01})...)
	// Export section: memory, _start, poly
	exp := []byte{3}
	exp = append(exp, 6)
	exp = append(exp, []byte("memory")...)
	exp = append(exp, 0x02, 0x00)
	exp = append(exp, 6)
	exp = append(exp, []byte("_start")...)
	exp = append(exp, 0x00, 0x02)
	exp = append(exp, 4)
	exp = append(exp, []byte("poly")...)
	exp = append(exp, 0x00, 0x03)
	m = append(m, s91Section(7, exp)...)
	// Code section:
	// _start: iov at 0 = (ptr=16, len=11); call fd_write(1, 0, 1, 8); drop; call proc_exit(0)
	bodyStart := []byte{
		0x00,
		0x41, 0x00, 0x41, 0x10, 0x36, 0x02, 0x00, // i32.store offset=0 addr=0 val=16
		0x41, 0x04, 0x41, 0x0b, 0x36, 0x02, 0x00, // i32.store offset=0 addr=4 val=11
		0x41, 0x01, 0x41, 0x00, 0x41, 0x01, 0x41, 0x08, 0x10, 0x00, 0x1a, // call fd_write; drop
		0x41, 0x00, 0x10, 0x01, // call proc_exit(0)
		0x0b,
	}
	// poly: block i32 { i32.const 7; br 0; i64.const 99; drop; unreachable; i32.add } end
	bodyPoly := []byte{
		0x00,
		0x02, 0x7f, // block i32
		0x41, 0x07, // i32.const 7
		0x0c, 0x00, // br 0
		0x00, // unreachable (stack polymorphic!)
		0x6a, // i32.add on unreachable stack (must pass validator!)
		0x0b,
		0x0b,
	}
	var codeSec []byte
	codeSec = append(codeSec, 2)
	codeSec = append(codeSec, s91EncodeU32(uint32(len(bodyStart)))...)
	codeSec = append(codeSec, bodyStart...)
	codeSec = append(codeSec, s91EncodeU32(uint32(len(bodyPoly)))...)
	codeSec = append(codeSec, bodyPoly...)
	m = append(m, s91Section(10, codeSec)...)
	// Data section: offset 16 = "hello wasm\n"
	dataBody := []byte{1, 0x00, 0x41, 0x10, 0x0b, 11}
	dataBody = append(dataBody, []byte("hello wasm\n")...)
	m = append(m, s91Section(11, dataBody)...)
	return m
}

func s91IndirectAndTrapWasm() []byte {
	var m []byte
	m = append(m, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	// Types: 0: (i32)->i32, 1: ()->i32, 2: (f64)->i32
	typeSec := []byte{
		3,
		0x60, 1, 0x7f, 1, 0x7f,
		0x60, 0, 1, 0x7f,
		0x60, 1, 0x7c, 1, 0x7f,
	}
	m = append(m, s91Section(1, typeSec)...)
	// Funcs: 0: inc(i32)->i32, 1: call_ind()->i32, 2: div0()->i32, 3: infLoop()->i32, 4: rec()->i32, 5: ftrap()->i32
	m = append(m, s91Section(3, []byte{6, 0, 1, 1, 1, 1, 1})...)
	// Table: 1 funcref min=1 max=1
	m = append(m, s91Section(4, []byte{1, 0x70, 0x01, 0x01, 0x01})...)
	// Export: call_ind(1), div0(2), inf(3), rec(4), ftrap(5)
	exp := []byte{5}
	for _, pair := range []struct {
		name string
		idx  byte
	}{
		{"call_ind", 1}, {"div0", 2}, {"inf", 3}, {"rec", 4}, {"ftrap", 5},
	} {
		exp = append(exp, byte(len(pair.name)))
		exp = append(exp, []byte(pair.name)...)
		exp = append(exp, 0x00, pair.idx)
	}
	m = append(m, s91Section(7, exp)...)
	// Elem: table 0 offset 0 -> [func 0]
	m = append(m, s91Section(9, []byte{1, 0x00, 0x41, 0x00, 0x0b, 1, 0x00})...)
	// Code:
	b0 := []byte{0x00, 0x20, 0x00, 0x41, 0x05, 0x6a, 0x0b}                               // local.get 0; i32.const 5; i32.add
	b1 := []byte{0x00, 0x41, 0x25, 0x41, 0x00, 0x11, 0x00, 0x00, 0x0b}                   // call_indirect type 0 idx 0 -> 37+5=42
	b2 := []byte{0x00, 0x41, 0x01, 0x41, 0x00, 0x6d, 0x0b}                               // 1 / 0 (trap!)
	b3 := []byte{0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x41, 0x00, 0x0b}                   // infinite loop
	b4 := []byte{0x00, 0x10, 0x04, 0x0b}                                                 // unbounded recursion
	b5 := []byte{0x00, 0x44, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xf8, 0x7f, 0xaa, 0x0b} // f64.const NaN; i32.trunc_f64_s (trap!)
	var code []byte
	code = append(code, 6)
	for _, b := range [][]byte{b0, b1, b2, b3, b4, b5} {
		code = append(code, s91EncodeU32(uint32(len(b)))...)
		code = append(code, b...)
	}
	m = append(m, s91Section(10, code)...)
	return m
}

func s91OneFunc(name string, param bool, body []byte) []byte {
	m := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	typ := []byte{1, 0x60, 0, 1, 0x7f}
	if param {
		typ = []byte{1, 0x60, 1, 0x7f, 1, 0x7f}
	}
	m = append(m, s91Section(1, typ)...)
	m = append(m, s91Section(3, []byte{1, 0})...)
	ex := append([]byte{1, byte(len(name))}, []byte(name)...)
	ex = append(ex, 0, 0)
	m = append(m, s91Section(7, ex)...)
	code := append([]byte{1}, s91EncodeU32(uint32(len(body)))...)
	code = append(code, body...)
	return append(m, s91Section(10, code)...)
}

func s91FibWasm(instructions int32) ([]byte, int32) {
	// Four initial instructions, loop header, 13 instructions/iteration, final
	// loop end, local.get and function end. Pad the remaining <13 with nop.
	rounds := (instructions - 8) / 13
	body := []byte{1, 4, 0x7f, 0x41}
	body = append(body, s91EncodeS32(rounds)...)
	body = append(body, 0x21, 0, 0x41, 1, 0x21, 2, 0x03, 0x40,
		0x20, 1, 0x20, 2, 0x6a, 0x21, 3, 0x20, 2, 0x21, 1, 0x20, 3, 0x21, 2,
		0x20, 0, 0x41, 1, 0x6b, 0x22, 0, 0x0d, 0, 0x0b)
	for i := int32(0); i < (instructions-8)%13; i++ {
		body = append(body, 1)
	}
	body = append(body, 0x20, 1, 0x0b)
	var a, b uint32 = 0, 1
	for i := int32(0); i < rounds; i++ {
		a, b = b, a+b
	}
	return s91OneFunc("fib", false, body), int32(a)
}
func s91Result(raw []byte, want int32) bool {
	// Decode actual return values, not a substring of an error/debug field.
	var v struct {
		Results []float64 `json:"results"`
	}
	return json.Unmarshal(raw, &v) == nil && len(v.Results) == 1 && v.Results[0] == float64(want)
}
func s91MakeStress(instructions int32) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, e := s8MakeDir(ctx, "s91-stress")
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer clean()
		code, want := s91FibWasm(instructions)
		p := filepath.Join(dir, "fib.wasm")
		if e = s8WriteFile(p, code); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "run", "--func", "fib", "--fuel", fmt.Sprint(instructions+10), p)
		if o.ExitCode != 0 || !s91Result(o.Stdout, want) {
			return s8Fail(fmt.Sprintf("fib expected %d, exit %d: %s %s", want, o.ExitCode, o.Stdout, o.Stderr), 1, o.PeakRSSBytes, o.Duration, o)
		}
		// depth(n) = if n == 0 then 0 else 1 + depth(n-1).
		depth := []byte{0, 0x20, 0, 0x45, 0x04, 0x7f, 0x41, 0, 0x05, 0x20, 0, 0x41, 1, 0x6b, 0x10, 0, 0x41, 1, 0x6a, 0x0b, 0x0b}
		dp := filepath.Join(dir, "depth.wasm")
		if e = s8WriteFile(dp, s91OneFunc("depth", true, depth)); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		d := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "run", "--func", "depth", "--args", "511", "--max-depth", "1024", dp)
		peak := s7MaxU64(o.PeakRSSBytes, d.PeakRSSBytes)
		dur := o.Duration + d.Duration
		if d.ExitCode != 0 || !s91Result(d.Stdout, 511) {
			return s8Fail(fmt.Sprintf("512-frame recursion: exit %d: %s", d.ExitCode, d.Stdout), 2, peak, dur, d)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
	}
}

func s91Cases() []TestCase {
	return []TestCase{
		{
			Name:        "wasm_polymorphic_and_wasi",
			Category:    CategorySmoke,
			Description: "Validate polymorphic stack typing (unreachable/br) and run WASI fd_write + proc_exit",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s91-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				wasmPath := filepath.Join(dir, "wasi_hello.wasm")
				if err := s8WriteFile(wasmPath, s91WasiHelloWasm()); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				vOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "validate", wasmPath)
				if vOut.ExitCode != 0 || string(vOut.Stdout) != "valid\n" {
					return s8Fail(fmt.Sprintf("validate failed exit=%d", vOut.ExitCode), 1, vOut.PeakRSSBytes, vOut.Duration, vOut)
				}
				rOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--wasi", wasmPath)
				peak := s7MaxU64(vOut.PeakRSSBytes, rOut.PeakRSSBytes)
				dur := vOut.Duration + rOut.Duration
				if rOut.ExitCode != 0 || string(rOut.Stdout) != "hello wasm\n" {
					return s8Fail(fmt.Sprintf("wasi run exit=%d stdout=%q", rOut.ExitCode, string(rOut.Stdout)), 2, peak, dur, rOut)
				}
				// A pure function result is JSON, unlike --wasi, whose stdout is the program's bytes.
				poly := filepath.Join(dir, "poly.wasm")
				if e := s8WriteFile(poly, s91OneFunc("poly", false, []byte{0, 0x41, 7, 0x0f, 0x7c, 0x1a, 0x41, 0, 0x0b})); e != nil {
					return CustomRunResult{Message: e.Error()}
				}
				pOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "poly", poly)
				peak = s7MaxU64(peak, pOut.PeakRSSBytes)
				dur += pOut.Duration
				if pOut.ExitCode != 0 || !s91Result(pOut.Stdout, 7) {
					return s8Fail(fmt.Sprintf("poly func exit=%d stdout=%q", pOut.ExitCode, string(pOut.Stdout)), 3, peak, dur, pOut)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "wasm_call_indirect_and_float_traps",
			Category:    CategoryConformance,
			Description: "Verify call_indirect table dispatch, integer div-by-zero trap, and bounded call-stack overflow trap",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s91-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				wasmPath := filepath.Join(dir, "traps.wasm")
				if err := s8WriteFile(wasmPath, s91IndirectAndTrapWasm()); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "call_ind", wasmPath)
				if o1.ExitCode != 0 || !s91Result(o1.Stdout, 42) {
					return s8Fail(fmt.Sprintf("call_ind expected 42, got exit=%d out=%q", o1.ExitCode, string(o1.Stdout)), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "div0", wasmPath)
				if o2.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("div0 expected exit 1, got %d", o2.ExitCode), 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
				}
				o3 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "rec", "--max-depth", "128", wasmPath)
				if o3.ExitCode != 1 || !strings.Contains(strings.ToLower(string(o3.Stderr)), "call stack exhausted") {
					return s8Fail(fmt.Sprintf("call-stack exhaustion expected exit 1, got %d", o3.ExitCode), 3, s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes), o1.Duration+o2.Duration+o3.Duration, o3)
				}
				o4 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "ftrap", wasmPath)
				peak := s7MaxU64(s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes), o4.PeakRSSBytes)
				dur := o1.Duration + o2.Duration + o3.Duration + o4.Duration
				if o4.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("float trunc NaN trap expected exit 1, got %d", o4.ExitCode), 4, peak, dur, o4)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 4, Message: "ok"}
			},
		},
		{
			Name:        "wasm_overlong_leb128_and_stack_underflow",
			Category:    CategoryAdversarial,
			Description: "Reject overlong LEB128 encoding, stack underflow, and halt infinite loop under --fuel limit",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s91-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				// Overlong 6-byte ULEB128 in type section size (exceeds 5-byte max for u32 in Wasm 1.0)
				overlong := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}
				badPath := filepath.Join(dir, "overlong.wasm")
				_ = s8WriteFile(badPath, overlong)
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "validate", badPath)
				if o1.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("overlong LEB128 expected exit 1, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}

				trapPath := filepath.Join(dir, "inf.wasm")
				_ = s8WriteFile(trapPath, s91IndirectAndTrapWasm())
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "run", "--func", "inf", "--fuel", "10000", trapPath)
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 1 || !strings.Contains(strings.ToLower(string(o2.Stderr)), "fuel exhausted") {
					return s8Fail(fmt.Sprintf("fuel exhaustion expected exit 1, got %d", o2.ExitCode), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name: "wasm_spec_polymorphic_and_ieee754", Category: CategoryConformance,
			Description: "Run generated wast2json-compatible MVP assertions and verify failures for deliberately false assertions", Timeout: 15 * time.Second, CustomRun: s91RunWastSuite,
		},
		{
			Name:        "stress_wasm_loop_1m_and_deep_calls",
			Category:    CategoryStress,
			Description: "Execute 100,000 vs 1,000,000 dynamic Fibonacci instructions and 512 valid recursive calls",
			Timeout:     45 * time.Second,
			CustomRun:   s91MakeStress(1_000_000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s91MakeStress(100_000),
					MaxRatio:       25.0,
				},
			},
		},
	}
}

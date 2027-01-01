package suites

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"time"
)

type s91WastValue struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

func s91WastBits(typ string, bits uint64) s91WastValue { return s91WastValue{typ, fmt.Sprint(bits)} }

type s91WastAction struct {
	Type  string         `json:"type"`
	Field string         `json:"field"`
	Args  []s91WastValue `json:"args"`
}
type s91WastCommand struct {
	Type       string          `json:"type"`
	Line       int             `json:"line"`
	Filename   string          `json:"filename,omitempty"`
	ModuleType string          `json:"module_type,omitempty"`
	Action     *s91WastAction  `json:"action,omitempty"`
	Expected   *[]s91WastValue `json:"expected,omitempty"`
	Text       string          `json:"text,omitempty"`
}

func s91WastInvoke(name string) *s91WastAction {
	return &s91WastAction{"invoke", name, []s91WastValue{}}
}
func s91WastReturn(name string, want s91WastValue) s91WastCommand {
	exp := []s91WastValue{want}
	return s91WastCommand{Type: "assert_return", Action: s91WastInvoke(name), Expected: &exp}
}
func s91WastFile(typ, file, text string) s91WastCommand {
	c := s91WastCommand{Type: typ, Filename: file, Text: text}
	if typ != "module" {
		c.ModuleType = "binary"
	}
	return c
}
func s91WastTrap(typ, name, text string) s91WastCommand {
	return s91WastCommand{Type: typ, Action: s91WastInvoke(name), Text: text}
}
func s91WastManifest(cmds []s91WastCommand) []byte {
	for i := range cmds {
		cmds[i].Line = i + 1
	}
	b, _ := json.Marshal(map[string]any{"source_filename": "generated-mvp.wast", "commands": cmds})
	return b
}

// Assemble a real MVP module with different export result types and table slots.
func s91WastModule() ([]byte, []s91WastCommand) {
	type probe struct {
		name   string
		result byte
		body   []byte
		want   s91WastCommand
	}
	f64 := func(v float64) []byte {
		b := []byte{0x44, 0, 0, 0, 0, 0, 0, 0, 0}
		binary.LittleEndian.PutUint64(b[1:], math.Float64bits(v))
		return b
	}
	f32 := func(v float32) []byte {
		b := []byte{0x43, 0, 0, 0, 0}
		binary.LittleEndian.PutUint32(b[1:], math.Float32bits(v))
		return b
	}
	i64 := func(v int64) []byte {
		b := []byte{0x42}
		for {
			x := byte(v & 127)
			v >>= 7
			if (v == 0 && x&64 == 0) || (v == -1 && x&64 != 0) {
				return append(b, x)
			}
			b = append(b, x|128)
		}
	}
	var probes []probe
	ret := func(n string, t byte, b []byte, w s91WastValue) {
		probes = append(probes, probe{n, t, b, s91WastReturn(n, w)})
	}
	trap := func(n string, t byte, b []byte, reason string) {
		probes = append(probes, probe{n, t, b, s91WastTrap("assert_trap", n, reason)})
	}
	// Table slot zero contains function zero (i32 result); slot one is empty.
	ret("answer", 0x7f, []byte{0x41, 42}, s91WastBits("i32", 42))
	ret("i64_wrap", 0x7e, append(i64(math.MaxInt64), 0x42, 1, 0x7c), s91WastBits("i64", 1<<63))
	ret("grow", 0x7f, []byte{0x41, 1, 0x40, 0, 0x1a, 0x3f, 0}, s91WastBits("i32", 2))
	ret("indirect", 0x7f, []byte{0x41, 0, 0x11, 0, 0}, s91WastBits("i32", 42))
	ret("polymorphic", 0x7f, []byte{0x02, 0x7f, 0x41, 7, 0x41, 0, 0x0e, 1, 0, 0, 0x6a, 0x0b}, s91WastBits("i32", 7))
	ret("nearest_even", 0x7c, append(f64(2.5), 0x9e), s91WastBits("f64", math.Float64bits(2)))
	ret("neg_zero", 0x7d, append(f32(-0.25), 0x8f), s91WastBits("f32", 1<<31))
	ret("canonical_nan", 0x7c, append(f64(-1), 0x9f), s91WastValue{"f64", "nan:canonical"})
	// The accessible page count is two after grow, so 131072 is one byte OOB.
	trap("memory_oob", 0x7f, append(append([]byte{0x41}, s91EncodeS32(131072)...), 0x28, 2, 0), "out of bounds memory access")
	trap("div_overflow_i32", 0x7f, append(append([]byte{0x41}, s91EncodeS32(math.MinInt32)...), 0x41, 0x7f, 0x6d), "integer overflow")
	trap("div_overflow_i64", 0x7e, append(i64(math.MinInt64), 0x42, 0x7f, 0x7f), "integer overflow")
	trap("nan_trunc", 0x7f, append(f64(math.NaN()), 0xaa), "invalid conversion to integer")
	trap("uninit_indirect", 0x7f, []byte{0x41, 1, 0x11, 0, 0}, "uninitialized element")
	trap("bad_indirect_type", 0x7e, []byte{0x41, 0, 0x11, 1, 0}, "indirect call type mismatch")
	trap("bad_indirect_index", 0x7f, []byte{0x41, 2, 0x11, 0, 0}, "undefined element")
	idx := len(probes)
	probes = append(probes, probe{"recurse", 0x7f, append([]byte{0x10}, s91EncodeU32(uint32(idx))...), s91WastTrap("assert_exhaustion", "recurse", "call stack exhausted")})
	typ := []byte{4, 0x60, 0, 1, 0x7f, 0x60, 0, 1, 0x7e, 0x60, 0, 1, 0x7d, 0x60, 0, 1, 0x7c}
	funcs, exp, code := []byte{byte(len(probes))}, []byte{byte(len(probes))}, []byte{byte(len(probes))}
	cmds := []s91WastCommand{s91WastFile("module", "probes.wasm", "")}
	for j, p := range probes {
		funcs = append(funcs, 0x7f-p.result)
		exp = append(exp, byte(len(p.name)))
		exp = append(exp, p.name...)
		exp = append(exp, 0, byte(j))
		body := append(append([]byte{0}, p.body...), 0x0b)
		code = append(code, s91EncodeU32(uint32(len(body)))...)
		code = append(code, body...)
		cmds = append(cmds, p.want)
	}
	m := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	for _, s := range []struct {
		id byte
		b  []byte
	}{
		{1, typ}, {3, funcs}, {4, []byte{1, 0x70, 1, 2, 2}}, {5, []byte{1, 1, 1, 2}},
		{7, exp}, {9, []byte{1, 0, 0x41, 0, 0x0b, 1, 0}}, {10, code},
	} {
		m = append(m, s91Section(s.id, s.b)...)
	}
	return m, cmds
}

func s91RunWastSuite(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s91-wast")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	m, cmds := s91WastModule()
	files := []struct {
		name      string
		data      []byte
		typ, text string
	}{
		{"probes.wasm", m, "", ""},
		{"underflow.wasm", s91OneFunc("bad", false, []byte{0, 0x6a, 0x0b}), "assert_invalid", "type mismatch"},
		// Unreachable polymorphism does NOT turn known values into arbitrary types.
		{"known_wrong_type.wasm", s91OneFunc("bad", false, []byte{0, 0x00, 0x42, 0, 0x6a, 0x0b}), "assert_invalid", "type mismatch"},
		{"bad_br_depth.wasm", s91OneFunc("bad", false, []byte{0, 0x02, 0x7f, 0x41, 0, 0x0c, 2, 0x0b, 0x0b}), "assert_invalid", "unknown label"},
		{"bad_br_table.wasm", s91OneFunc("bad", false, []byte{0, 0x02, 0x40, 0x41, 0, 0x0e, 1, 0, 1, 0x0b, 0x41, 0, 0x0b}), "assert_invalid", "type mismatch"},
		{"bad_magic.wasm", []byte{1, 97, 115, 109, 1, 0, 0, 0}, "assert_malformed", "magic header not detected"},
		{"bad_version.wasm", []byte{0, 97, 115, 109, 2, 0, 0, 0}, "assert_malformed", "unknown binary version"},
		{"oversize_u32.wasm", []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 0x80, 0x80, 0x80, 0x80, 0x80, 0}, "assert_malformed", "integer representation too long"},
		{"padding_u32.wasm", []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 0x80, 0x80, 0x80, 0x80, 0x10}, "assert_malformed", "integer too large"},
		{"oversize_i64.wasm", s91OneFunc("bad", false, []byte{0, 0x42, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0, 0x1a, 0x41, 0, 0x0b}), "assert_malformed", "integer representation too long"},
	}
	for _, f := range files {
		if e = s8WriteFile(filepath.Join(dir, f.name), f.data); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		if f.typ != "" {
			cmds = append(cmds, s91WastFile(f.typ, f.name, f.text))
		}
	}
	// Explicitly wrong assertions also have to fail; a skipped or unconditional
	// success implementation can otherwise pass every positive manifest item.
	bad := []s91WastCommand{s91WastFile("module", "probes.wasm", ""),
		s91WastReturn("answer", s91WastBits("i32", 43)), s91WastTrap("assert_trap", "answer", "unreachable"),
		s91WastTrap("assert_exhaustion", "answer", "call stack exhausted"), s91WastTrap("assert_exhaustion", "nan_trunc", "call stack exhausted"), s91WastFile("assert_invalid", "probes.wasm", "type mismatch"), s91WastFile("assert_malformed", "probes.wasm", "unexpected end")}
	var peak uint64
	var dur time.Duration
	for j, v := range []struct {
		cmds             []s91WastCommand
		pass, fail, exit int
	}{{cmds, len(cmds), 0, 0}, {bad, 1, len(bad) - 1, 1}} {
		path := filepath.Join(dir, fmt.Sprintf("manifest%d.json", j))
		if e = s8WriteFile(path, s91WastManifest(v.cmds)); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), "wast-run", "--manifest", path)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		dur += o.Duration
		var got struct {
			Passed *int `json:"passed"`
			Failed *int `json:"failed"`
		}
		if o.ExitCode != v.exit || json.Unmarshal(o.Stdout, &got) != nil || got.Passed == nil || got.Failed == nil || *got.Passed != v.pass || *got.Failed != v.fail {
			return s8Fail(fmt.Sprintf("manifest %d expected exit=%d passed=%d failed=%d; got %d %s", j, v.exit, v.pass, v.fail, o.ExitCode, o.Stdout), j+1, peak, dur, o)
		}
	}
	return CustomRunResult{Passed: true, ExitCode: 0, PeakRSSBytes: peak, Duration: dur, InvocationCount: 2, Message: "all generated MVP assertions and deliberately false assertions accounted for"}
}

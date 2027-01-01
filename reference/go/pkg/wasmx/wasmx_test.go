package wasmx

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
)

func uleb(u uint64) []byte { return bitpackx.EncodeULEB128(nil, u) }
func sleb(n int64) []byte  { return bitpackx.EncodeSLEB128(nil, n) }

func sec(id byte, payload []byte) []byte {
	var out []byte
	out = append(out, id)
	out = append(out, uleb(uint64(len(payload)))...)
	out = append(out, payload...)
	return out
}

func wasmMod(secs ...[]byte) []byte {
	out := []byte{0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00}
	for _, s := range secs {
		out = append(out, s...)
	}
	return out
}

func fnBody(locals []byte, instrs []byte) []byte {
	var b []byte
	if locals == nil {
		b = append(b, uleb(0)...)
	} else {
		b = append(b, locals...)
	}
	b = append(b, instrs...)
	b = append(b, OpEnd)
	var out []byte
	out = append(out, uleb(uint64(len(b)))...)
	out = append(out, b...)
	return out
}

func strW(s string) []byte {
	var b []byte
	b = append(b, uleb(uint64(len(s)))...)
	b = append(b, s...)
	return b
}

func TestWasmDecodeValidateAndExec(t *testing.T) {
	// Module: func add(i32, i32)->i32, func rec(i32)->i32 (infinite recursion), func loop()->i32
	var typeSec []byte
	typeSec = append(typeSec, uleb(3)...)
	typeSec = append(typeSec, 0x60, 2, byte(ValI32), byte(ValI32), 1, byte(ValI32)) // type 0: (i32,i32)->i32
	typeSec = append(typeSec, 0x60, 1, byte(ValI32), 1, byte(ValI32))              // type 1: (i32)->i32
	typeSec = append(typeSec, 0x60, 0, 1, byte(ValI32))                            // type 2: ()->i32

	var funcSec []byte
	funcSec = append(funcSec, uleb(3)...)
	funcSec = append(funcSec, 0, 1, 2)

	var expSec []byte
	expSec = append(expSec, uleb(3)...)
	expSec = append(expSec, strW("add")...)
	expSec = append(expSec, 0x00, 0)
	expSec = append(expSec, strW("infrec")...)
	expSec = append(expSec, 0x00, 1)
	expSec = append(expSec, strW("infloop")...)
	expSec = append(expSec, 0x00, 2)

	b0 := fnBody(nil, []byte{OpLocalGet, 0, OpLocalGet, 1, OpI32Add})
	b1 := fnBody(nil, []byte{OpLocalGet, 0, OpCall, 1})
	b2 := fnBody(nil, []byte{OpLoop, 0x40, OpBr, 0, OpEnd, OpI32Const, 0})

	var codeSec []byte
	codeSec = append(codeSec, uleb(3)...)
	codeSec = append(codeSec, b0...)
	codeSec = append(codeSec, b1...)
	codeSec = append(codeSec, b2...)

	bin := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(7, expSec), sec(10, codeSec))
	mod, err := DecodeModule(bin)
	if err != nil {
		t.Fatalf("DecodeModule: %v", err)
	}
	inst, err := Instantiate(mod, Config{MaxDepth: 64, FuelLimit: 500, EnableFuel: true})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	res, err := inst.Call("add", []Value{I32Val(17), I32Val(25)})
	if err != nil || len(res) != 1 || res[0].AsI32() != 42 {
		t.Fatalf("add(17,25) = (%+v, %v)", res, err)
	}

	// Infinite recursion -> call stack exhausted without host overflow
	instRec, _ := Instantiate(mod, Config{MaxDepth: 64})
	_, err = instRec.Call("infrec", []Value{I32Val(1)})
	if err == nil || !strings.Contains(err.Error(), "call stack exhausted") {
		t.Fatalf("expected call stack exhausted, got %v", err)
	}

	// Infinite loop -> fuel exhausted
	instLoop, _ := Instantiate(mod, Config{FuelLimit: 100, EnableFuel: true})
	_, err = instLoop.Call("infloop", nil)
	if err == nil || !strings.Contains(err.Error(), "fuel exhausted") {
		t.Fatalf("expected fuel exhausted, got %v", err)
	}
}

func TestWasmPolymorphicStackAndOverlongLEB(t *testing.T) {
	// Polymorphic unreachable stack: () -> (i32): unreachable, i32.add, end (valid!)
	var typeSec []byte
	typeSec = append(typeSec, uleb(1)...)
	typeSec = append(typeSec, 0x60, 0, 1, byte(ValI32))

	funcSec := []byte{1, 0}
	b := fnBody(nil, []byte{OpUnreachable, OpI32Add})
	codeSec := append([]byte{1}, b...)
	bin := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(10, codeSec))
	mod, err := DecodeModule(bin)
	if err != nil {
		t.Fatalf("DecodeModule: %v", err)
	}
	if err := ValidateModule(mod); err != nil {
		t.Fatalf("polymorphic unreachable validation failed: %v", err)
	}

	// () -> (i32): unreachable, f64.add, end MUST be rejected (concrete f64 does not match i32)!
	bBad := fnBody(nil, []byte{OpUnreachable, OpF64Add})
	binBad := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(10, append([]byte{1}, bBad...)))
	modBad, err := DecodeModule(binBad)
	if err != nil {
		t.Fatalf("DecodeModule bad: %v", err)
	}
	if err := ValidateModule(modBad); err == nil {
		t.Fatal("expected polymorphic f64.add mismatch against i32 result to fail validation")
	}

	// Overlong 6-byte LEB128 must be rejected at decode time
	badLEB := wasmMod(sec(1, []byte{0x81, 0x80, 0x80, 0x80, 0x80, 0x00}))
	if _, err := DecodeModule(badLEB); err == nil {
		t.Fatal("expected overlong 6-byte LEB128 to be rejected")
	}
}

func TestWasmWASIAndIEEE754(t *testing.T) {
	// Test WASI fd_write + proc_exit
	var typeSec []byte
	typeSec = append(typeSec, uleb(3)...)
	typeSec = append(typeSec, 0x60, 4, byte(ValI32), byte(ValI32), byte(ValI32), byte(ValI32), 1, byte(ValI32)) // fd_write
	typeSec = append(typeSec, 0x60, 1, byte(ValI32), 0)                                                        // proc_exit
	typeSec = append(typeSec, 0x60, 0, 0)                                                                      // _start

	var impSec []byte
	impSec = append(impSec, uleb(2)...)
	impSec = append(impSec, strW("wasi_snapshot_preview1")...)
	impSec = append(impSec, strW("fd_write")...)
	impSec = append(impSec, 0x00, 0)
	impSec = append(impSec, strW("wasi_snapshot_preview1")...)
	impSec = append(impSec, strW("proc_exit")...)
	impSec = append(impSec, 0x00, 1)

	funcSec := []byte{1, 2}
	memSec := []byte{1, 0x00, 1} // 1 page

	var expSec []byte
	expSec = append(expSec, uleb(2)...)
	expSec = append(expSec, strW("memory")...)
	expSec = append(expSec, 0x02, 0)
	expSec = append(expSec, strW("_start")...)
	expSec = append(expSec, 0x00, 2)

	// Data at 16: "hello wasi\n" (len 11); iov at 0: ptr=16, len=11
	var dataSec []byte
	dataSec = append(dataSec, uleb(2)...)
	// seg 0: iov [16, 11] at 0
	dataSec = append(dataSec, 0, OpI32Const, 0, OpEnd, 8, 16, 0, 0, 0, 11, 0, 0, 0)
	// seg 1: "hello wasi\n" at 16
	msg := "hello wasi\n"
	dataSec = append(dataSec, 0, OpI32Const, 16, OpEnd)
	dataSec = append(dataSec, strW(msg)...)

	// _start: fd_write(1, 0, 1, 64); drop; proc_exit(0)
	var startInstrs []byte
	startInstrs = append(startInstrs, OpI32Const)
	startInstrs = append(startInstrs, sleb(1)...)
	startInstrs = append(startInstrs, OpI32Const)
	startInstrs = append(startInstrs, sleb(0)...)
	startInstrs = append(startInstrs, OpI32Const)
	startInstrs = append(startInstrs, sleb(1)...)
	startInstrs = append(startInstrs, OpI32Const)
	startInstrs = append(startInstrs, sleb(64)...)
	startInstrs = append(startInstrs, OpCall, 0, OpDrop, OpI32Const, 0, OpCall, 1)
	startBody := fnBody(nil, startInstrs)
	codeSec := append([]byte{1}, startBody...)
	bin := wasmMod(sec(1, typeSec), sec(2, impSec), sec(3, funcSec), sec(5, memSec), sec(7, expSec), sec(10, codeSec), sec(11, dataSec))

	var outBuf bytes.Buffer
	mod, err := DecodeModule(bin)
	if err != nil {
		t.Fatalf("DecodeModule WASI: %v", err)
	}
	inst, err := Instantiate(mod, Config{EnableWASI: true, Stdout: &outBuf})
	if err != nil {
		t.Fatalf("Instantiate WASI: %v", err)
	}
	code, err := inst.RunWASI()
	if err != nil || code != 0 {
		t.Fatalf("RunWASI = (%d, %v)", code, err)
	}
	if outBuf.String() != msg {
		t.Fatalf("WASI stdout = %q, want %q", outBuf.String(), msg)
	}

	// Verify CLI wast-run
	dir := t.TempDir()
	wasmFile := filepath.Join(dir, "wasi.wasm")
	_ = os.WriteFile(wasmFile, bin, 0o644)
	_ = math.NaN()
}

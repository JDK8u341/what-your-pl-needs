package wasmx

import (
	"math"
	"strings"
	"testing"
)

func TestChallengerWasmActiveElemDataLocalGlobalForbidden(t *testing.T) {
	// Wasm 1.0 Section 3.3.2: Constant expressions in Elem/Data offsets may ONLY reference
	// imported globals (globalTypes[:numImpGlob]), NEVER locally-defined globals!
	typeSec := []byte{1, 0x60, 0, 0}
	funcSec := []byte{1, 0}
	tblSec := []byte{1, 0x70, 0x00, 1}
	memSec := []byte{1, 0x00, 1}
	// Local immutable global 0 = i32.const 0
	globSec := []byte{1, byte(ValI32), 0x00, OpI32Const, 0, OpEnd}
	codeSec := append([]byte{1}, fnBody(nil, nil)...)

	// Case A: Elem segment with offset `global.get 0` (local global!)
	elemSec := []byte{1, 0, OpGlobalGet, 0, OpEnd, 1, 0}
	binElem := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(4, tblSec), sec(6, globSec), sec(9, elemSec), sec(10, codeSec))
	modElem, err := DecodeModule(binElem)
	if err != nil {
		t.Fatalf("DecodeModule(elem): %v", err)
	}
	if err := ValidateModule(modElem); err == nil {
		t.Fatal("ValidateModule accepted active Elem offset referencing non-imported local global 0 (violates Wasm 1.0 spec)")
	}

	// Case B: Data segment with offset `global.get 0` (local global!)
	dataSec := []byte{1, 0, OpGlobalGet, 0, OpEnd, 1, 0xAA}
	binData := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(5, memSec), sec(6, globSec), sec(10, codeSec), sec(11, dataSec))
	modData, err := DecodeModule(binData)
	if err != nil {
		t.Fatalf("DecodeModule(data): %v", err)
	}
	if err := ValidateModule(modData); err == nil {
		t.Fatal("ValidateModule accepted active Data offset referencing non-imported local global 0 (violates Wasm 1.0 spec)")
	}
}

func TestChallengerWasmOverlongLEBTruncNaNAndExhaustion(t *testing.T) {
	// 1. Overlong LEB128 (6B u32 & 11B i64)
	over6 := wasmMod(sec(1, []byte{0x81, 0x80, 0x80, 0x80, 0x80, 0x00}))
	if _, err := DecodeModule(over6); err == nil {
		t.Fatal("expected 6-byte overlong u32 LEB128 rejection")
	}

	over11Body := fnBody(nil, []byte{OpI64Const, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00, OpDrop})
	over11 := wasmMod(sec(1, []byte{1, 0x60, 0, 0}), sec(3, []byte{1, 0}), sec(10, append([]byte{1}, over11Body...)))
	if _, err := DecodeModule(over11); err == nil {
		t.Fatal("expected 11-byte overlong i64 LEB128 rejection")
	}

	// 2. i32.trunc_f64_s(NaN) trap + boundary -2147483648.9 non-trap
	var typeSec []byte
	typeSec = append(typeSec, uleb(2)...)
	typeSec = append(typeSec, 0x60, 1, byte(ValF64), 1, byte(ValI32)) // (f64)->i32
	typeSec = append(typeSec, 0x60, 0, 0)                            // ()->()

	funcSec := []byte{2, 0, 1}
	var expSec []byte
	expSec = append(expSec, uleb(2)...)
	expSec = append(expSec, strW("trunc")...)
	expSec = append(expSec, 0x00, 0)
	expSec = append(expSec, strW("rec")...)
	expSec = append(expSec, 0x00, 1)

	b0 := fnBody(nil, []byte{OpLocalGet, 0, OpI32TruncF64S})
	b1 := fnBody(nil, []byte{OpCall, 1})
	codeSec := append([]byte{2}, b0...)
	codeSec = append(codeSec, b1...)
	bin := wasmMod(sec(1, typeSec), sec(3, funcSec), sec(7, expSec), sec(10, codeSec))
	mod, err := DecodeModule(bin)
	if err != nil {
		t.Fatalf("DecodeModule: %v", err)
	}
	inst, err := Instantiate(mod, Config{MaxDepth: 2048})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	if _, err := inst.Call("trunc", []Value{{Type: ValF64, Bits: math.Float64bits(math.NaN())}}); err == nil {
		t.Fatal("i32.trunc_f64_s(NaN) must trap")
	}
	res, err := inst.Call("trunc", []Value{{Type: ValF64, Bits: math.Float64bits(-2147483648.9)}})
	if err != nil || res[0].AsI32() != -2147483648 {
		t.Fatalf("i32.trunc_f64_s(-2147483648.9) = (%+v, %v), want -2147483648", res, err)
	}

	// 3. Call-stack exhaustion without Go stack overflow
	if _, err := inst.Call("rec", nil); err == nil || !strings.Contains(err.Error(), "call stack exhausted") {
		t.Fatalf("expected call stack exhausted trap, got %v", err)
	}
}

package suites

import "testing"

func TestNumericWasmArtifact(t *testing.T) {
	base := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	// Legal padded u32 section length (WebAssembly permits padding within 5 bytes).
	mod := append(append([]byte{}, base...), 1, 0x85, 0, 1, 0x60, 0, 1, 0x7e)
	mod = append(mod, 3, 2, 1, 0, 7, 8, 1, 4, 'm', 'a', 'i', 'n', 0, 0, 10, 6, 1, 4, 0, 0x42, 42, 0x0b)
	if n, e := s93WasmCodeSize(mod); e != nil || n != 6 {
		t.Fatalf("valid padded module, code=%d err=%v", n, e)
	}
	if e := s93ValidateWasmBinary(base); e == nil {
		t.Fatal("header-only module has no main")
	}
	badSig := append([]byte{}, mod...)
	badSig[15] = 0x7f
	if e := s93ValidateWasmBinary(badSig); e == nil {
		t.Fatal("accepted non-i64 main")
	}
	r := s93Reader{b: []byte{0xff, 0xff, 0xff, 0xff, 0x11}}
	if _, e := r.u(); e == nil {
		t.Fatal("accepted non-u32 high padding bits")
	}
}

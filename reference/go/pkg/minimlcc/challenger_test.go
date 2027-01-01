package minimlcc

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wasmx"
)

func TestChallengerMiniMLWasm4MiBMarkSweepOver6_4MiB(t *testing.T) {
	// Allocate > 6.4 MiB of short-lived closures + ADT nodes inside fixed 4 MiB linear memory (max_pages=64).
	// Each iteration allocates: closure (~16B) + 3 ADT Cons nodes (3 * 24B = 72B) = 88B/iter.
	// 120,000 iterations * 88B = ~10.56 MiB (> 6.4 MiB, > 2.5x the 4 MiB ceiling!).
	src := `
type 'a list = Nil | Cons of 'a * 'a list

let rec churn n acc =
  if n = 0 then acc
  else
    let k = n % 5 in
    let f = fun x -> x + k in
    let xs = Cons (f 1, Cons (f 2, Cons (f 3, Nil))) in
    let v = match xs with
      | Nil -> 0
      | Cons (a, Cons (b, Cons (c, _))) -> a + b + c
      | Cons (a, _) -> a
    in
    churn (n - 1) (acc + v)

let ans = churn 120000 0
`
	wb, err := CompileToWasm(src, 1)
	if err != nil {
		t.Fatalf("CompileToWasm: %v", err)
	}
	mod, err := wasmx.DecodeModule(wb)
	if err != nil {
		t.Fatalf("DecodeModule: %v", err)
	}
	if len(mod.Memories) != 1 || !mod.Memories[0].Limits.HasMax || mod.Memories[0].Limits.Max != 64 {
		t.Fatalf("expected memory max_pages=64 (4 MiB), got %+v", mod.Memories)
	}
	inst, err := wasmx.Instantiate(mod, wasmx.Config{MaxMemPages: 64, MaxDepth: 64})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	res, err := inst.Call("main", nil)
	if err != nil {
		t.Fatalf("Call(main) failed (GC/TCO failure?): %v", err)
	}
	if len(inst.MemoryBytes()) > 64*65536 {
		t.Fatalf("memory grew past 4 MiB: %d", len(inst.MemoryBytes()))
	}
	// Expected: sum_{n=1..120000} ((1+k)+(2+k)+(3+k)) where k = n%5.
	// Every 5 iterations k sums 0+1+2+3+4=10, 3*10 + 5*6 = 60 per 5 iters => 24000 * 60 = 1440000.
	if res[0].AsI64() != 1440000 {
		t.Fatalf("churn result = %d, want 1440000", res[0].AsI64())
	}
}

func TestChallengerMiniMLWasm1MTCOAndOptSize(t *testing.T) {
	tcoSrc := `
let rec loop n acc =
  if n = 0 then acc else loop (n - 1) (acc + 1)
let ans = loop 1000000 0
`
	wb, err := CompileToWasm(tcoSrc, 1)
	if err != nil {
		t.Fatalf("CompileToWasm: %v", err)
	}
	mod, _ := wasmx.DecodeModule(wb)
	// Restrict MaxDepth to 32 to prove 1M iterations use TCO loop, not Wasm call stack!
	inst, err := wasmx.Instantiate(mod, wasmx.Config{MaxMemPages: 64, MaxDepth: 32})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	res, err := inst.Call("main", nil)
	if err != nil {
		t.Fatalf("1M tail-recursive loop failed under MaxDepth=32: %v", err)
	}
	if res[0].AsI64() != 1000000 {
		t.Fatalf("1M loop result = %d, want 1000000", res[0].AsI64())
	}

	optSrc := `
let a = (2 + 3) * (4 + 5)
let b = if false then 111 else a + 0
let dead = 999 * 888
let c = (b * 1) + (b * 1)
`
	wb0, err := CompileToWasm(optSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	wb1, err := CompileToWasm(optSrc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(wb1) >= len(wb0) {
		t.Fatalf("expected -O1 size (%d) < -O0 size (%d)", len(wb1), len(wb0))
	}
}

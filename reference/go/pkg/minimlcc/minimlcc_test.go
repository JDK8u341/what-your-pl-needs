package minimlcc

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wasmx"
)

func runWasmMain(t *testing.T, src string, opt int) (int64, int) {
	t.Helper()
	wb, err := CompileToWasm(src, opt)
	if err != nil {
		t.Fatalf("CompileToWasm(opt=%d): %v", opt, err)
	}
	mod, err := wasmx.DecodeModule(wb)
	if err != nil {
		t.Fatalf("DecodeModule: %v", err)
	}
	inst, err := wasmx.Instantiate(mod, wasmx.Config{MaxMemPages: 64})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	res, err := inst.Call("main", nil)
	if err != nil {
		t.Fatalf("Call(main): %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d", len(res))
	}
	return res[0].AsI64(), len(wb)
}

func TestMiniMLWasmClosuresADTOptAndTCO(t *testing.T) {
	// 1. Curried closures + ADT fold/map + records
	src := `
type 'a list = Nil | Cons of 'a * 'a list
type pair = { a: int; b: int }

let rec map f xs =
  match xs with
  | Nil -> Nil
  | Cons (h, t) -> Cons (f h, map f t)

let rec fold f acc xs =
  match xs with
  | Nil -> acc
  | Cons (h, t) -> fold f (f acc h) t

let make_adder k = fun x -> x + k
let p = { a = 10; b = 20 }
let xs = Cons (1, Cons (2, Cons (3, Nil)))
let ys = map (make_adder p.a) xs
let ans = fold (fun acc x -> acc + x) p.b ys
`
	v, _ := runWasmMain(t, src, 1)
	if v != (11 + 12 + 13 + 20) {
		t.Fatalf("closures+ADT result = %d, want 56", v)
	}

	// 2. -O1 vs -O0 code size reduction
	optSrc := `
let x = (10 + 20) * 3 - (40 / 2)
let dead = (99 * 77) + (12 * 34)
let y = if true then (x + 0) * 1 else 999
let z = (y + 5) + (y + 5)
`
	v0, sz0 := runWasmMain(t, optSrc, 0)
	v1, sz1 := runWasmMain(t, optSrc, 1)
	if v0 != v1 || v1 != 150 {
		t.Fatalf("O0=%d O1=%d, want 150", v0, v1)
	}
	if sz1 >= sz0 {
		t.Fatalf("expected -O1 size (%d) < -O0 size (%d)", sz1, sz0)
	}

	// 3. 1,000,000-iteration tail recursion via TCO loop
	tcoSrc := `
let rec sum_to n acc =
  if n = 0 then acc else sum_to (n - 1) (acc + n)
let ans = sum_to 1000000 0
`
	vt, _ := runWasmMain(t, tcoSrc, 1)
	if vt != 500000500000 {
		t.Fatalf("TCO 1M sum = %d, want 500000500000", vt)
	}
}

func TestMiniMLWasm4MiBMarkSweepGC100k(t *testing.T) {
	// Allocate 100,000 short-lived closures and ADT Cons nodes inside 4 MiB (max_pages=64).
	// Without Mark-Sweep GC, 100k * (~32 bytes + closure ~24 bytes) > 5.6 MiB -> OOM trap!
	gcSrc := `
type 'a list = Nil | Cons of 'a * 'a list

let rec churn n acc =
  if n = 0 then acc
  else
    let f = fun x -> x + (n % 7) in
    let node = Cons (f 1, Cons (f 2, Nil)) in
    let inc = match node with
      | Nil -> 0
      | Cons (a, Cons (b, _)) -> a + b
      | Cons (a, _) -> a
    in
    churn (n - 1) (acc + inc)

let ans = churn 100000 0
`
	v, _ := runWasmMain(t, gcSrc, 1)
	if v <= 0 {
		t.Fatalf("expected positive GC churn sum, got %d", v)
	}
}

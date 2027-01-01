package ffix

/*
#include "ffi_c.h"
*/
import "C"
import (
	"sync"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// SortItem mirrors C WypnSortItem { int32_t key; uint32_t flags; double weight; }.
type SortItem struct {
	Key    int32
	Flags  uint32
	Weight float64
}

type sortCmpFn func(a, b SortItem) int32
type foldStepFn func(acc, val int64) int64

var (
	cbMu       sync.Mutex
	nextCtxID  uint64 = 1
	sortCtxs          = mapx.New[uint64, sortCmpFn](hashU64, eqU64)
	foldCtxs          = mapx.New[uint64, foldStepFn](hashU64, eqU64)
)

func hashU64(k uint64) uint64 { return k ^ (k >> 33) }
func eqU64(a, b uint64) bool  { return a == b }

func registerSortCtx(fn sortCmpFn) uint64 {
	cbMu.Lock()
	defer cbMu.Unlock()
	id := nextCtxID
	nextCtxID++
	sortCtxs.Put(id, fn)
	return id
}

func unregisterSortCtx(id uint64) {
	cbMu.Lock()
	defer cbMu.Unlock()
	sortCtxs.Delete(id)
}

func registerFoldCtx(fn foldStepFn) uint64 {
	cbMu.Lock()
	defer cbMu.Unlock()
	id := nextCtxID
	nextCtxID++
	foldCtxs.Put(id, fn)
	return id
}

func unregisterFoldCtx(id uint64) {
	cbMu.Lock()
	defer cbMu.Unlock()
	foldCtxs.Delete(id)
}

//export goSortCmpTrampoline
func goSortCmpTrampoline(a *C.WypnSortItem, b *C.WypnSortItem, userCtx unsafe.Pointer) C.int32_t {
	id := uint64(uintptr(userCtx))
	cbMu.Lock()
	fn, ok := sortCtxs.Get(id)
	cbMu.Unlock()
	if !ok || fn == nil {
		return 0
	}
	ia := SortItem{Key: int32(a.key), Flags: uint32(a.flags), Weight: float64(a.weight)}
	ib := SortItem{Key: int32(b.key), Flags: uint32(b.flags), Weight: float64(b.weight)}
	return C.int32_t(fn(ia, ib))
}

//export goFoldStepTrampoline
func goFoldStepTrampoline(acc C.int64_t, val C.int64_t, userCtx unsafe.Pointer) C.int64_t {
	id := uint64(uintptr(userCtx))
	cbMu.Lock()
	fn, ok := foldCtxs.Get(id)
	cbMu.Unlock()
	if !ok || fn == nil {
		return acc
	}
	return C.int64_t(fn(int64(acc), int64(val)))
}

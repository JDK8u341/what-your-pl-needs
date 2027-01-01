//go:build windows

package harness

import (
	"fmt"
	"unsafe"
)

var procSoakHandleCount = modKernel32.NewProc("GetProcessHandleCount")

func (b *winManagedBackend) ResourceSample() (uint64, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.proc == 0 {
		return 0, 0, fmt.Errorf("process exited")
	}
	var m winProcessMemoryCounters
	m.CB = uint32(unsafe.Sizeof(m))
	p := procK32GetProcessMemoryInfo
	if p.Find() != nil {
		p = procPsapiGetProcessMemInfo
	}
	if p.Find() != nil {
		return 0, 0, fmt.Errorf("GetProcessMemoryInfo unavailable")
	}
	ok, _, err := p.Call(uintptr(b.proc), uintptr(unsafe.Pointer(&m)), uintptr(m.CB))
	if ok == 0 {
		return 0, 0, err
	}
	var cnt uint32
	ok, _, err = procSoakHandleCount.Call(uintptr(b.proc), uintptr(unsafe.Pointer(&cnt)))
	if ok == 0 {
		return 0, 0, err
	}
	return uint64(m.WorkingSetSize), int(cnt), nil
}

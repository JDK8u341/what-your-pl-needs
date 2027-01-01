//go:build windows

package shmipcx

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	modKernel32    = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = modKernel32.NewProc("LockFileEx")
	procUnlockEx   = modKernel32.NewProc("UnlockFileEx")
)

const lockfileExclusiveLock = 0x00000002

type platformMapping struct {
	hMap syscall.Handle
	addr uintptr
	buf  []byte
}

func mapFilePlatform(f *os.File, size int) (*platformMapping, error) {
	hMap, err := syscall.CreateFileMapping(syscall.Handle(f.Fd()), nil, syscall.PAGE_READWRITE, 0, uint32(size), nil)
	if err != nil {
		return nil, fmt.Errorf("CreateFileMapping: %w", err)
	}
	addr, err := syscall.MapViewOfFile(hMap, syscall.FILE_MAP_WRITE|syscall.FILE_MAP_READ, 0, 0, uintptr(size))
	if err != nil {
		_ = syscall.CloseHandle(hMap)
		return nil, fmt.Errorf("MapViewOfFile: %w", err)
	}
	buf := unsafe.Slice((*byte)(unsafe.Pointer(addr)), size)
	return &platformMapping{
		hMap: hMap,
		addr: addr,
		buf:  buf,
	}, nil
}

func (m *platformMapping) bytes() []byte {
	return m.buf
}

func (m *platformMapping) close() error {
	if m == nil {
		return nil
	}
	var firstErr error
	if m.addr != 0 {
		_ = syscall.FlushViewOfFile(m.addr, 0)
		if err := syscall.UnmapViewOfFile(m.addr); err != nil {
			firstErr = err
		}
		m.addr = 0
		m.buf = nil
	}
	if m.hMap != 0 {
		if err := syscall.CloseHandle(m.hMap); err != nil && firstErr == nil {
			firstErr = err
		}
		m.hMap = 0
	}
	return firstErr
}

func lockFileEx(f *os.File) error {
	var ol syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock),
		0,
		0xFFFFFFFF,
		0xFFFFFFFF,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		return fmt.Errorf("LockFileEx: %w", err)
	}
	return nil
}

func unlockFileEx(f *os.File) error {
	var ol syscall.Overlapped
	r1, _, err := procUnlockEx.Call(
		f.Fd(),
		0,
		0xFFFFFFFF,
		0xFFFFFFFF,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		return fmt.Errorf("UnlockFileEx: %w", err)
	}
	return nil
}

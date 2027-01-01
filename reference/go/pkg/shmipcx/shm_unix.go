//go:build !windows

package shmipcx

import (
	"fmt"
	"os"
	"syscall"
)

type platformMapping struct {
	buf []byte
}

func mapFilePlatform(f *os.File, size int) (*platformMapping, error) {
	mem, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap: %w", err)
	}
	return &platformMapping{buf: mem}, nil
}

func (m *platformMapping) bytes() []byte {
	return m.buf
}

func (m *platformMapping) close() error {
	if m == nil || m.buf == nil {
		return nil
	}
	err := syscall.Munmap(m.buf)
	m.buf = nil
	return err
}

func lockFileEx(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			return nil
		}
		if err != syscall.EINTR {
			return fmt.Errorf("flock LOCK_EX: %w", err)
		}
	}
}

func unlockFileEx(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		if err == nil {
			return nil
		}
		if err != syscall.EINTR {
			return fmt.Errorf("flock LOCK_UN: %w", err)
		}
	}
}

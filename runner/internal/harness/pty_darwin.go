//go:build darwin

package harness

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	ptyTIOCPTYGRANT uintptr = 0x20007454
	ptyTIOCPTYUNLK  uintptr = 0x20007452
	ptyTIOCPTYGNAME uintptr = 0x40807453
	ptyTIOCSWINSZ   uintptr = 0x80087467
)

func openOSPTY() (master *os.File, slave *os.File, err error) {
	mfd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	master = os.NewFile(uintptr(mfd), "/dev/ptmx")

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ptyTIOCPTYGRANT, 0); errno != 0 {
		_ = master.Close()
		return nil, nil, fmt.Errorf("ioctl TIOCPTYGRANT: %w", errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ptyTIOCPTYUNLK, 0); errno != 0 {
		_ = master.Close()
		return nil, nil, fmt.Errorf("ioctl TIOCPTYUNLK: %w", errno)
	}

	var nameBuf [128]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ptyTIOCPTYGNAME, uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
		_ = master.Close()
		return nil, nil, fmt.Errorf("ioctl TIOCPTYGNAME: %w", errno)
	}
	idx := bytes.IndexByte(nameBuf[:], 0)
	if idx < 0 {
		idx = len(nameBuf)
	}
	slavePath := string(nameBuf[:idx])
	sfd, err := syscall.Open(slavePath, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("open %s: %w", slavePath, err)
	}
	slave = os.NewFile(uintptr(sfd), slavePath)
	return master, slave, nil
}

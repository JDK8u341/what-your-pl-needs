//go:build linux

package tuix

import "syscall"

const (
	ioctlGetTermios uintptr = 0x5401 // TCGETS
	ioctlSetTermios uintptr = 0x5402 // TCSETS
	ioctlGetWinsize uintptr = 0x5413 // TIOCGWINSZ
)

func makeRawTermios(t *syscall.Termios) {
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
}

//go:build windows

package walkx

import (
	"os"
	"syscall"
)

func fileIDFromOS(path string, info os.FileInfo, follow bool) FileID {
	_ = info
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return FileID{}
	}
	flags := uint32(syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if !follow {
		// FILE_FLAG_OPEN_REPARSE_POINT = 0x00200000
		flags |= 0x00200000
	}
	h, err := syscall.CreateFile(
		p,
		0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		flags,
		0,
	)
	if err != nil {
		return FileID{}
	}
	defer syscall.CloseHandle(h)

	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		return FileID{}
	}
	ino := (uint64(fi.FileIndexHigh) << 32) | uint64(fi.FileIndexLow)
	return FileID{
		Dev: uint64(fi.VolumeSerialNumber),
		Ino: ino,
	}
}

func isExecFile(name string, info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if (info.Mode() & 0o111) != 0 {
		return true
	}
	// Deterministic cross-platform executable check on Windows by extension.
	n := len(name)
	if n >= 4 {
		ext := name[n-4:]
		if ext == ".exe" || ext == ".EXE" || ext == ".bat" || ext == ".BAT" ||
			ext == ".cmd" || ext == ".CMD" || ext == ".com" || ext == ".COM" {
			return true
		}
	}
	if n >= 3 {
		ext := name[n-3:]
		if ext == ".sh" || ext == ".SH" {
			return true
		}
	}
	return false
}

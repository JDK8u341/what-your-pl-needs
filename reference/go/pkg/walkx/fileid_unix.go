//go:build !windows

package walkx

import (
	"os"
	"syscall"
)

func fileIDFromOS(path string, info os.FileInfo, follow bool) FileID {
	if info == nil {
		var err error
		if follow {
			info, err = os.Stat(path)
		} else {
			info, err = os.Lstat(path)
		}
		if err != nil {
			return FileID{}
		}
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return FileID{
			Dev: uint64(st.Dev),
			Ino: uint64(st.Ino),
		}
	}
	return FileID{}
}

func isExecFile(_ string, info os.FileInfo) bool {
	if info == nil {
		return false
	}
	return (info.Mode() & 0o111) != 0
}

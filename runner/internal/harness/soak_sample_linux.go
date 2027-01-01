//go:build linux

package harness

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func (b *unixManagedBackend) ResourceSample() (uint64, int, error) {
	dir := fmt.Sprintf("/proc/%d", b.pid)
	raw, e := os.ReadFile(dir + "/statm")
	if e != nil {
		return 0, 0, e
	}
	f := strings.Fields(string(raw))
	if len(f) < 2 {
		return 0, 0, fmt.Errorf("invalid /proc statm")
	}
	pages, e := strconv.ParseUint(f[1], 10, 64)
	if e != nil {
		return 0, 0, e
	}
	fds, e := os.ReadDir(dir + "/fd")
	if e != nil {
		return 0, 0, e
	}
	return pages * uint64(os.Getpagesize()), len(fds), nil
}

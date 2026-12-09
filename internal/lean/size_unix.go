//go:build unix

package lean

import (
	"os"
	"syscall"
)

// fileSizes returns the apparent size and the disk usage (512-byte blocks)
// of a file. A file with more than one hard link is counted once: counted is
// false for every link after the first.
func fileSizes(info os.FileInfo, _ string, links *linkSet) (asize, dsize int64, counted bool) {
	asize = info.Size()
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return asize, asize, true
	}
	if st.Nlink > 1 && !links.first([2]uint64{uint64(st.Dev), uint64(st.Ino)}) { //nolint:unconvert // types differ by platform
		return 0, 0, false
	}
	return asize, int64(st.Blocks) * 512, true //nolint:unconvert // types differ by platform
}

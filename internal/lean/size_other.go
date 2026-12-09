//go:build !windows && !unix

package lean

import "os"

// fileSizes returns the apparent size of a file for both its sizes: this
// platform tells no disk usage.
func fileSizes(info os.FileInfo, _ string, _ *linkSet) (asize, dsize int64, counted bool) {
	return info.Size(), info.Size(), true
}

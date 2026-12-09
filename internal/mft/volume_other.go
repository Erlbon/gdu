//go:build !windows

package mft

import (
	"errors"
	"fmt"
)

// Volume is an NTFS volume opened for reading its file table; only Windows
// opens one.
type Volume struct {
	MountPath string
	Rel       string
}

// OpenVolume fails here: the file table is only read on Windows.
func OpenVolume(string) (*Volume, error) {
	return nil, fmt.Errorf("the file table is only read on Windows: %w", errors.ErrUnsupported)
}

// ReadAt reads nothing.
func (*Volume) ReadAt([]byte, int64) (int, error) { return 0, errors.ErrUnsupported }

// Close does nothing.
func (*Volume) Close() error { return nil }

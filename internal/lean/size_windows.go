//go:build windows

package lean

import (
	"errors"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fileAttributeRecallOnOpen       = 0x40000
	fileAttributeRecallOnDataAccess = 0x400000
)

var procGetCompressedFileSizeW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCompressedFileSizeW")

// fileSizes returns the apparent size and the disk usage of a file, as gdu's
// own walk counts them on Windows: a cloud file not held locally takes
// nothing, a compressed or sparse file what it occupies, any other file its
// size, as Windows tells no block allocation. Hard links are not told apart.
func fileSizes(info os.FileInfo, path string, _ *linkSet) (asize, dsize int64, counted bool) {
	asize = info.Size()
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return asize, asize, true
	}
	attrs := data.FileAttributes
	if attrs&(fileAttributeRecallOnOpen|fileAttributeRecallOnDataAccess) != 0 {
		return asize, 0, true
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 &&
		attrs&(windows.FILE_ATTRIBUTE_COMPRESSED|windows.FILE_ATTRIBUTE_SPARSE_FILE) != 0 {
		if size, err := compressedFileSize(path); err == nil {
			return asize, size, true
		}
	}
	return asize, asize, true
}

func compressedFileSize(path string) (int64, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var high uint32
	low, _, err := procGetCompressedFileSizeW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == 0xFFFFFFFF && !errors.Is(err, windows.ERROR_SUCCESS) {
		return 0, err
	}
	return int64(high)<<32 | int64(uint32(low)), nil
}

//go:build windows

package mft

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Volume is an NTFS volume opened for reading its file table.
type Volume struct {
	handle windows.Handle
	// MountPath is where the volume is mounted, such as `C:\`.
	MountPath string
	// Rel is the scanned path relative to MountPath, "" for the root.
	Rel string
}

// OpenVolume opens the NTFS volume holding path, read only. It fails with an
// error wrapping errors.ErrUnsupported when the file table cannot be read
// there: a network drive, another filesystem than NTFS (FAT, exFAT, ReFS),
// or no administrator rights.
func OpenVolume(path string) (*Volume, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(abs, `\\`) && !strings.HasPrefix(abs, `\\?\`) {
		return nil, fmt.Errorf("%s is a network path: %w", path, errors.ErrUnsupported)
	}
	mount, err := volumePathName(abs)
	if err != nil {
		return nil, fmt.Errorf("finding the volume of %s: %w (%w)", path, err, errors.ErrUnsupported)
	}
	mountPtr, err := windows.UTF16PtrFromString(mount)
	if err != nil {
		return nil, err
	}
	if windows.GetDriveType(mountPtr) == windows.DRIVE_REMOTE {
		return nil, fmt.Errorf("%s is a network drive: %w", mount, errors.ErrUnsupported)
	}
	fsName := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeInformation(mountPtr, nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		return nil, fmt.Errorf("reading the filesystem of %s: %w (%w)", mount, err, errors.ErrUnsupported)
	}
	if fs := windows.UTF16ToString(fsName); fs != "NTFS" {
		return nil, fmt.Errorf("%s holds %s, not NTFS: %w", mount, fs, errors.ErrUnsupported)
	}

	handle, err := openDevice(mount)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, fmt.Errorf("reading the file table of %s needs administrator rights: %w", mount, errors.ErrUnsupported)
		}
		return nil, fmt.Errorf("opening the volume %s: %w (%w)", mount, err, errors.ErrUnsupported)
	}
	rel := strings.Trim(abs[min(len(mount), len(abs)):], `\`)
	return &Volume{handle: handle, MountPath: mount, Rel: rel}, nil
}

// volumePathName returns the mount point of the volume holding path, with a
// trailing backslash, such as `C:\` or `C:\mnt\data\`.
func volumePathName(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, len(path)+windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &buf[0], uint32(len(buf))); err != nil {
		return "", err
	}
	mount := windows.UTF16ToString(buf)
	if !strings.HasSuffix(mount, `\`) {
		mount += `\`
	}
	return mount, nil
}

// openDevice opens the volume mounted at mount: by its volume GUID path,
// which also serves a volume mounted in a folder, or else by its drive
// letter.
func openDevice(mount string) (windows.Handle, error) {
	var device string
	mountPtr, err := windows.UTF16PtrFromString(mount)
	if err != nil {
		return windows.InvalidHandle, err
	}
	guid := make([]uint16, 64)
	if err := windows.GetVolumeNameForVolumeMountPoint(mountPtr, &guid[0], uint32(len(guid))); err == nil {
		device = strings.TrimSuffix(windows.UTF16ToString(guid), `\`)
	} else if len(mount) == 3 && mount[1] == ':' {
		device = `\\.\` + mount[:2]
	} else {
		return windows.InvalidHandle, err
	}
	devicePtr, err := windows.UTF16PtrFromString(device)
	if err != nil {
		return windows.InvalidHandle, err
	}
	// Unbuffered: the table is read once, straight from the disk, and
	// does not push gigabytes through the file cache; a cold start, as on
	// a rescue stick, is then no slower than any other.
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	h, err := windows.CreateFile(devicePtr, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_NO_BUFFERING, 0)
	if err == nil {
		return h, nil
	}
	return windows.CreateFile(devicePtr, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
}

// ReadAt reads the volume from off, which must be a whole number of
// sectors, as must len(p). The volume is read unbuffered, which needs a
// buffer aligned in memory: p is read through one when it is not.
func (v *Volume) ReadAt(p []byte, off int64) (int, error) {
	if len(p) > 0 && !isAligned(p) {
		buf := alignedBuffer(len(p))
		n, err := v.readAt(buf, off)
		copy(p, buf[:n])
		return n, err
	}
	return v.readAt(p, off)
}

func (v *Volume) readAt(p []byte, off int64) (int, error) {
	total := 0
	for total < len(p) {
		at := off + int64(total)
		ov := windows.Overlapped{Offset: uint32(at), OffsetHigh: uint32(at >> 32)}
		var n uint32
		err := windows.ReadFile(v.handle, p[total:], &n, &ov)
		total += int(n)
		if errors.Is(err, windows.ERROR_HANDLE_EOF) {
			return total, io.EOF
		}
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.EOF
		}
	}
	return total, nil
}

// Close closes the volume.
func (v *Volume) Close() error {
	return windows.CloseHandle(v.handle)
}

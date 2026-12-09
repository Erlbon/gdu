// Package lean holds a disk usage tree that stays small however many files
// are scanned: every directory keeps its totals, but only the files at or
// above a size threshold keep a name of their own. The files below it are
// lumped into one entry per directory. The tree is built while the scan runs,
// by a folder walk (Walk) or from an NTFS file table (package mft), and is
// written out as gdu/ncdu JSON with WriteJSON.
package lean

import (
	"cmp"
	"slices"
)

// DefaultMinFileSize is the size from which a file keeps an entry of its own.
const DefaultMinFileSize = 1 << 20

// LumpName is the name of the entry holding the small files of a directory.
// Windows does not allow < and > in file names, so it cannot clash with a
// real file there; the ianitor_lump marker tells it apart elsewhere.
const LumpName = "<small files>"

// Options say which files keep an entry of their own.
type Options struct {
	// MinFileSize is the size (apparent or on disk, whichever is larger)
	// from which a file is kept by name; smaller files are lumped. 0 keeps
	// every file.
	MinFileSize int64
}

// Keeps reports whether a file of these sizes keeps an entry of its own.
func (o Options) Keeps(asize, dsize int64) bool {
	return max(asize, dsize) >= o.MinFileSize
}

// File is a file kept by name.
type File struct {
	Name  string
	Asize int64
	Dsize int64
}

// Lump adds up the small files of one directory.
type Lump struct {
	Asize int64
	Dsize int64
	Count int64
}

// Dir is a directory of the lean tree.
type Dir struct {
	Name  string
	Dirs  []*Dir
	Files []File
	Small Lump
	// ReadError is set when the directory could not be read in full.
	ReadError bool

	// Totals, filled in by Finish: the sizes and the number of files of
	// everything below the directory, and gdu's item count (the directory
	// itself, its files and its directories, all levels down).
	Asize int64
	Dsize int64
	Count int64
	Items int64

	// bookkeeping of the $MFT scan: the record of the parent, and whether
	// the directory's own record has been read
	parentRef uint32
	seen      bool
	kept      bool
}

// MarkKept marks d and every directory below it as part of the tree written,
// see Kept.
func MarkKept(d *Dir) {
	d.kept = true
	for _, sub := range d.Dirs {
		MarkKept(sub)
	}
}

// Kept reports whether MarkKept marked d.
func Kept(d *Dir) bool { return d.kept }

// MarkSeen records, for package mft, what the directory's own record says: its name and the
// record of its parent.
func MarkSeen(d *Dir, name string, parentRef uint32) {
	d.Name, d.parentRef, d.seen = name, parentRef, true
}

// Seen reports whether the directory's own record has been read, so that it
// is known to be a directory.
func Seen(d *Dir) bool { return d.seen }

// ParentRef is the record of the directory's parent, see MarkSeen.
func ParentRef(d *Dir) uint32 { return d.parentRef }

// Add counts a file of the directory: by name when opts keep it, otherwise
// in the lump. name is only called for a file that is kept.
func (d *Dir) Add(opts Options, name func() string, asize, dsize int64) {
	if opts.Keeps(asize, dsize) {
		d.Files = append(d.Files, File{Name: name(), Asize: asize, Dsize: dsize})
		return
	}
	d.Small.Asize += asize
	d.Small.Dsize += dsize
	d.Small.Count++
}

// Fold puts every directory below d smaller than minDirSize (apparent or on
// disk, whichever is larger) into the lump of its parent, with all it
// holds, so it is no entry of its own. The totals of the directories kept
// stay exact. It runs after Finish; d itself is always kept. 0 keeps every
// directory.
func Fold(d *Dir, minDirSize int64) {
	if minDirSize <= 0 {
		return
	}
	kept := d.Dirs[:0]
	for _, sub := range d.Dirs {
		if max(sub.Asize, sub.Dsize) < minDirSize {
			d.Small.Asize += sub.Asize
			d.Small.Dsize += sub.Dsize
			d.Small.Count += sub.Count
			continue
		}
		Fold(sub, minDirSize)
		kept = append(kept, sub)
	}
	clear(d.Dirs[len(kept):])
	d.Dirs = kept
}

// Entries is the number of entries the JSON of d holds: its directories,
// files and lumps, d included.
func Entries(d *Dir) int64 {
	n := 1 + int64(len(d.Files))
	if d.Small.Count > 0 {
		n++
	}
	for _, sub := range d.Dirs {
		n += Entries(sub)
	}
	return n
}

// Finish adds up the totals of d and everything below it, and sorts the
// entries of every directory largest first (by disk usage, then by name), so
// the output does not depend on the order the scan found them in.
func Finish(d *Dir) {
	d.Asize, d.Dsize, d.Count = d.Small.Asize, d.Small.Dsize, d.Small.Count
	d.Items = 1 + d.Small.Count + int64(len(d.Files))
	for _, f := range d.Files {
		d.Asize += f.Asize
		d.Dsize += f.Dsize
	}
	d.Count += int64(len(d.Files))
	for _, sub := range d.Dirs {
		Finish(sub)
		d.Asize += sub.Asize
		d.Dsize += sub.Dsize
		d.Count += sub.Count
		d.Items += sub.Items
	}
	slices.SortFunc(d.Files, func(a, b File) int {
		return cmp.Or(cmp.Compare(b.Dsize, a.Dsize), cmp.Compare(b.Asize, a.Asize), cmp.Compare(a.Name, b.Name))
	})
	slices.SortFunc(d.Dirs, func(a, b *Dir) int {
		return cmp.Or(cmp.Compare(b.Dsize, a.Dsize), cmp.Compare(b.Asize, a.Asize), cmp.Compare(a.Name, b.Name))
	})
}

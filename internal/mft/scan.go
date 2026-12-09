package mft

import (
	"errors"
	"io"
	"math"
	"strings"

	"github.com/dundee/gdu/v6/internal/lean"
)

// rootRecord is the record of a volume's root directory.
const rootRecord = 5

// firstUserRecord is the first record that is no NTFS metadata file
// ($MFT, $LogFile, $Bitmap and so on, and the $Extend directory). Those are
// left out, as the ordinary folder walk never sees them.
const firstUserRecord = 16

// Tree is the lean tree of a whole volume, as read from its file table.
type Tree struct {
	// Root is the volume's root directory.
	Root *lean.Dir
	// Records is the number of records read that hold a file record (in
	// use or not), InUse those in use.
	Records uint64
	InUse   uint64

	// for CountTypes: the directories by record, and every file by the
	// record of its directory, its extension and its disk usage
	dirs  map[uint32]*lean.Dir
	types *lean.Types
	files fileTypes
}

// fileType is what CountTypes needs of a file: 16 bytes.
type fileType struct {
	parent uint32
	ext    uint32
	dsize  int64
}

// fileTypes holds the fileType of every file, in chunks, so that growing it
// never copies what it holds.
type fileTypes struct {
	chunks [][]fileType
}

const fileTypeChunk = 1 << 16

func (f *fileTypes) add(parent, ext uint32, dsize int64) {
	n := len(f.chunks)
	if n == 0 || len(f.chunks[n-1]) == fileTypeChunk {
		f.chunks = append(f.chunks, make([]fileType, 0, fileTypeChunk))
		n++
	}
	f.chunks[n-1] = append(f.chunks[n-1], fileType{parent, ext, dsize})
}

// extInfo is what the extension records of a file hold for it.
type extInfo struct {
	name     string
	parent   uint32
	nameRank int
	hasData  bool
	size     int64
	alloc    int64
}

// pending is a file whose base record lacks its size or name, held until the
// extension records have all been read.
type pending struct {
	ref    uint32
	isDir  bool
	name   string
	parent uint32
	rank   int
	size   int64
	alloc  int64
	data   bool
}

// scanner builds the tree while the records are read, in the order they lie
// in the table: a file is counted into its directory at once, whether or not
// the directory's own record has been read yet.
type scanner struct {
	opts    lean.Options
	types   *lean.Types
	dirs    map[uint32]*lean.Dir
	ext     map[uint32]*extInfo
	pending []pending
	tree    Tree
}

// Scan reads the file table of the NTFS volume src and returns its lean tree,
// not yet finished (see lean.Finish). When types is not nil, the extension
// of every file is noted, to be counted into types by CountTypes once the
// part of the tree to write is known.
func Scan(src io.ReaderAt, opts lean.Options, types *lean.Types) (*Tree, error) {
	r, err := NewReader(src)
	if err != nil {
		return nil, err
	}
	return scanReader(r, opts, types)
}

func scanReader(r *Reader, opts lean.Options, types *lean.Types) (*Tree, error) {
	if r.RecordCount() > math.MaxUint32 {
		return nil, errors.New("the file table has more records than this reader counts")
	}
	s := &scanner{
		opts:  opts,
		types: types,
		dirs:  make(map[uint32]*lean.Dir, r.RecordCount()/16),
		ext:   map[uint32]*extInfo{},
	}
	if err := r.ReadAll(s.record); err != nil {
		return nil, err
	}
	s.resolvePending()
	root, ok := s.dirs[rootRecord]
	if !ok || !lean.Seen(root) {
		return nil, errors.New("the file table has no root directory")
	}
	s.link()
	s.tree.Root = root
	s.tree.dirs, s.tree.types = s.dirs, types
	return &s.tree, nil
}

func (s *scanner) dir(ref uint32) *lean.Dir {
	d, ok := s.dirs[ref]
	if !ok {
		d = &lean.Dir{}
		s.dirs[ref] = d
	}
	return d
}

func (s *scanner) record(rec *Record) {
	s.tree.Records++
	if !rec.InUse {
		return
	}
	s.tree.InUse++
	ref := uint32(rec.Number)
	if rec.Base != 0 {
		s.extension(rec)
		return
	}
	if ref < firstUserRecord && ref != rootRecord {
		return
	}
	needsData := !rec.IsDir && !rec.HasData
	if rec.HasAttributeList && (needsData || rec.NameRank == 0) {
		p := pending{
			ref: ref, isDir: rec.IsDir, parent: uint32(rec.Parent), rank: rec.NameRank,
			size: rec.Size, alloc: rec.Alloc, data: rec.HasData,
		}
		if rec.NameRank > 0 {
			p.name = decodeName(rec.Name)
		}
		s.pending = append(s.pending, p)
		return
	}
	if rec.NameRank == 0 {
		// no name, no place in the tree
		return
	}
	if rec.IsDir {
		if ref == rootRecord {
			lean.MarkSeen(s.dir(ref), "", rootRecord)
			return
		}
		lean.MarkSeen(s.dir(ref), decodeName(rec.Name), uint32(rec.Parent))
		return
	}
	name := rec.Name
	s.dir(uint32(rec.Parent)).Add(s.opts, func() string { return decodeName(name) }, rec.Size, rec.Alloc)
	if s.types != nil {
		s.tree.files.add(uint32(rec.Parent), s.types.UTF16NameID(name), rec.Alloc)
	}
}

// extension keeps what an extension record holds for its base record.
func (s *scanner) extension(rec *Record) {
	if !rec.HasData && rec.NameRank == 0 {
		return
	}
	base := uint32(rec.Base)
	e := s.ext[base]
	if e == nil {
		e = &extInfo{}
		s.ext[base] = e
	}
	if rec.HasData && !e.hasData {
		e.hasData, e.size, e.alloc = true, rec.Size, rec.Alloc
	}
	if rec.NameRank > e.nameRank {
		e.nameRank, e.name, e.parent = rec.NameRank, decodeName(rec.Name), uint32(rec.Parent)
	}
}

// resolvePending counts the files whose parts lay in extension records.
func (s *scanner) resolvePending() {
	for _, p := range s.pending {
		if e := s.ext[p.ref]; e != nil {
			if !p.data && e.hasData {
				p.data, p.size, p.alloc = true, e.size, e.alloc
			}
			if e.nameRank > p.rank {
				p.rank, p.name, p.parent = e.nameRank, e.name, e.parent
			}
		}
		if p.rank == 0 {
			continue
		}
		if p.isDir {
			if p.ref == rootRecord {
				lean.MarkSeen(s.dir(p.ref), "", rootRecord)
			} else {
				lean.MarkSeen(s.dir(p.ref), p.name, p.parent)
			}
			continue
		}
		name := p.name
		s.dir(p.parent).Add(s.opts, func() string { return name }, max(p.size, 0), max(p.alloc, 0))
		if s.types != nil {
			s.tree.files.add(p.parent, s.types.NameID(name), max(p.alloc, 0))
		}
	}
	s.pending, s.ext = nil, nil
}

// link hangs every directory read into its parent. Directories whose parent
// was never read as a directory (deleted, or the metadata left out) are not
// reached from the root and are dropped with what they hold.
func (s *scanner) link() {
	for ref, d := range s.dirs {
		if ref == rootRecord || !lean.Seen(d) {
			continue
		}
		parent, ok := s.dirs[lean.ParentRef(d)]
		if !ok || !lean.Seen(parent) || parent == d {
			continue
		}
		parent.Dirs = append(parent.Dirs, d)
	}
}

// CountTypes counts by extension, into the types given to Scan, the files of
// root and the directories below it as the tree now holds them: after a part
// of the volume was chosen (Find) or directories were left out. Files the
// tree does not hold, such as those of the NTFS metadata folder $Extend, are
// not counted. Call it once.
func (t *Tree) CountTypes(root *lean.Dir) {
	if t.types == nil {
		return
	}
	lean.MarkKept(root)
	for _, chunk := range t.files.chunks {
		for _, f := range chunk {
			if d := t.dirs[f.parent]; d != nil && lean.Kept(d) {
				t.types.AddID(f.ext, f.dsize)
			}
		}
	}
	t.files = fileTypes{}
}

// Find returns the directory at rel, a path relative to the root of the
// tree such as `Users\erlend`, matching names without regard to case as
// Windows does. It is nil when there is none.
func Find(root *lean.Dir, rel string) *lean.Dir {
	d := root
	for part := range strings.FieldsFuncSeq(rel, func(r rune) bool { return r == '\\' || r == '/' }) {
		if part == "." {
			continue
		}
		var next *lean.Dir
		for _, sub := range d.Dirs {
			if strings.EqualFold(sub.Name, part) {
				next = sub
				break
			}
		}
		if next == nil {
			return nil
		}
		d = next
	}
	return d
}

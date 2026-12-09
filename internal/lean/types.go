package lean

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Keys of Types for what is no single extension.
const (
	// NoExtension holds the files whose name has no dot.
	NoExtension = ""
	// OtherTypes holds the extensions past the top ones (see Types.Top), and
	// those longer than MaxExtension.
	OtherTypes = "*"
)

// MaxExtension is the longest extension counted under its own name, dot
// included; a longer one (a name such as "backup.2026-12-09_1200") is no
// file type and counts under OtherTypes.
const MaxExtension = 16

// TypeTotal is the disk usage and the number of the files of one extension.
type TypeTotal struct {
	Ext   string
	Dsize int64
	Count int64
}

// Types adds up the files by extension: lower case, with the dot. Every
// extension seen gets a number (an ID), so a scan can note the type of a file
// in four bytes and count it later. It is not safe for use by several
// goroutines at once.
type Types struct {
	ids    map[string]uint32
	totals []TypeTotal
	buf    [MaxExtension]byte
}

// NewTypes returns an empty count.
func NewTypes() *Types {
	return &Types{ids: map[string]uint32{}}
}

// AddName counts a file by the extension of its name.
func (t *Types) AddName(name string, dsize int64) {
	t.AddID(t.NameID(name), dsize)
}

// AddUTF16Name counts a file by the extension of its UTF-16LE name.
func (t *Types) AddUTF16Name(name []byte, dsize int64) {
	t.AddID(t.UTF16NameID(name), dsize)
}

// AddID counts a file of the extension id, from NameID or UTF16NameID.
func (t *Types) AddID(id uint32, dsize int64) {
	t.totals[id].Dsize += dsize
	t.totals[id].Count++
}

// NameID returns the ID of the extension of name, counting nothing.
func (t *Types) NameID(name string) uint32 {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return t.id(nil, NoExtension)
	}
	ext := name[i:]
	if len(ext) > MaxExtension {
		return t.id(nil, OtherTypes)
	}
	n := 0
	for j := 0; j < len(ext); j++ {
		c := ext[j]
		if c >= utf8.RuneSelf {
			return t.id(nil, strings.ToLower(ext))
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		t.buf[n] = c
		n++
	}
	return t.id(t.buf[:n], "")
}

// UTF16NameID returns the ID of the extension of a UTF-16LE name, without
// decoding the whole name.
func (t *Types) UTF16NameID(name []byte) uint32 {
	dot := -1
	for i := len(name) - 2; i >= 0; i -= 2 {
		if name[i] == '.' && name[i+1] == 0 {
			dot = i
			break
		}
	}
	if dot < 0 {
		return t.id(nil, NoExtension)
	}
	ext := name[dot:]
	if len(ext)/2 > MaxExtension {
		return t.id(nil, OtherTypes)
	}
	n := 0
	for i := 0; i+1 < len(ext); i += 2 {
		c := ext[i]
		if ext[i+1] != 0 || c >= utf8.RuneSelf {
			return t.NameID(decodeUTF16(ext))
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		t.buf[n] = c
		n++
	}
	return t.id(t.buf[:n], "")
}

// id returns the ID of the extension given as bytes (looked up without
// making a string) or else as s, numbering it when it is new.
func (t *Types) id(key []byte, s string) uint32 {
	var id uint32
	var ok bool
	if key != nil {
		if id, ok = t.ids[string(key)]; ok {
			return id
		}
		s = string(key)
	} else {
		id, ok = t.ids[s]
	}
	if ok {
		return id
	}
	id = uint32(len(t.totals))
	t.ids[s] = id
	t.totals = append(t.totals, TypeTotal{Ext: s})
	return id
}

// Merge adds the counts of o.
func (t *Types) Merge(o *Types) {
	for _, v := range o.totals {
		id := t.id(nil, v.Ext)
		t.totals[id].Dsize += v.Dsize
		t.totals[id].Count += v.Count
	}
}

// Top returns the n extensions taking most disk space, largest first, and
// the rest added up under OtherTypes, last, when there is any.
func (t *Types) Top(n int) []TypeTotal {
	all := make([]TypeTotal, 0, len(t.totals))
	other := TypeTotal{Ext: OtherTypes}
	for _, v := range t.totals {
		switch {
		case v.Count == 0:
		case v.Ext == OtherTypes:
			other.Dsize += v.Dsize
			other.Count += v.Count
		default:
			all = append(all, v)
		}
	}
	slices.SortFunc(all, func(a, b TypeTotal) int {
		return cmp.Or(cmp.Compare(b.Dsize, a.Dsize), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Ext, b.Ext))
	})
	if len(all) > n {
		for _, v := range all[n:] {
			other.Dsize += v.Dsize
			other.Count += v.Count
		}
		all = all[:n]
	}
	if other.Count > 0 {
		all = append(all, other)
	}
	return all
}

func decodeUTF16(b []byte) string {
	runes := make([]rune, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u := rune(b[i]) | rune(b[i+1])<<8
		if 0xD800 <= u && u < 0xDC00 && i+3 < len(b) {
			u2 := rune(b[i+2]) | rune(b[i+3])<<8
			if 0xDC00 <= u2 && u2 < 0xE000 {
				runes = append(runes, (u-0xD800)<<10+(u2-0xDC00)+0x10000)
				i += 2
				continue
			}
		}
		if 0xD800 <= u && u < 0xE000 {
			u = utf8.RuneError
		}
		runes = append(runes, u)
	}
	return string(runes)
}

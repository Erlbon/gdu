// Package mft reads the file table ($MFT) of an NTFS volume straight from the
// volume, in large sequential chunks, and builds the lean disk usage tree of
// package lean from it. Reading the volume needs administrator rights; the
// parsing itself is plain Go over bytes and is tested on made-up volumes.
//
// The reader is a translation of the one in Roda (Roda.Search.Ntfs), with the
// disk usage added: the allocated size of every file and the parts of a file
// held in extension records.
package mft

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
	"unicode/utf8"
)

// Attribute types read from a record.
const (
	typeStandardInformation = 0x10
	typeAttributeList       = 0x20
	typeFileName            = 0x30
	typeData                = 0x80
	typeEnd                 = 0xFFFFFFFF
)

const fileMagic = 0x454C4946 // "FILE"

// Flags of a non-resident attribute.
const (
	attrCompressed = 0x0001
	attrSparse     = 0x8000
)

// Record flags.
const (
	recordInUse     = 0x1
	recordDirectory = 0x2
)

// Namespaces of a $FILE_NAME.
const (
	nsPOSIX       = 0
	nsWin32       = 1
	nsDOS         = 2
	nsWin32AndDOS = 3
)

var le = binary.LittleEndian

// errNotNTFS says the volume is no NTFS volume.
var errNotNTFS = errors.New("not an NTFS volume")

// Boot holds what the reader needs of the NTFS boot sector.
type Boot struct {
	BytesPerSector int
	ClusterSize    int
	MftLcn         int64
	RecordSize     int
}

// parseBoot reads an NTFS boot sector.
func parseBoot(s []byte) (Boot, error) {
	if len(s) < 512 || string(s[3:11]) != "NTFS    " {
		return Boot{}, errNotNTFS
	}
	bps := int(le.Uint16(s[0x0B:]))
	spcRaw := int(s[0x0D])
	spc := spcRaw
	if spcRaw > 0x80 {
		spc = 1 << (256 - spcRaw)
	}
	if bps < 256 || bps&(bps-1) != 0 || spc == 0 {
		return Boot{}, errNotNTFS
	}
	cluster := bps * spc
	cpr := int(int8(s[0x40]))
	recordSize := 0
	if cpr > 0 {
		recordSize = cpr * cluster
	} else if -cpr < 31 {
		recordSize = 1 << -cpr
	}
	if recordSize < 256 || recordSize > 65536 || recordSize%bps != 0 && bps%recordSize != 0 {
		return Boot{}, errNotNTFS
	}
	return Boot{
		BytesPerSector: bps,
		ClusterSize:    cluster,
		MftLcn:         int64(le.Uint64(s[0x30:])),
		RecordSize:     recordSize,
	}, nil
}

// applyFixup puts back the last two bytes of every sector of a record (the
// update sequence). It is false for a record that is torn or none at all.
func applyFixup(rec []byte, bytesPerSector int) bool {
	if len(rec) < 48 || le.Uint32(rec) != fileMagic {
		return false
	}
	usaOffset := int(le.Uint16(rec[4:]))
	usaCount := int(le.Uint16(rec[6:]))
	if usaCount == 0 || usaOffset+usaCount*2 > len(rec) {
		return false
	}
	usn := le.Uint16(rec[usaOffset:])
	for i := 1; i < usaCount; i++ {
		pos := i*bytesPerSector - 2
		if pos+2 > len(rec) {
			break
		}
		if le.Uint16(rec[pos:]) != usn {
			return false
		}
		rec[pos] = rec[usaOffset+i*2]
		rec[pos+1] = rec[usaOffset+i*2+1]
	}
	return true
}

// Record holds the facts read of one file record. Name points into the
// buffer the record was read from and is valid until the next record.
type Record struct {
	Number uint64
	InUse  bool
	IsDir  bool
	// Base is the base record of an extension record, 0 for a base record.
	Base uint64
	// HasAttributeList says some attributes may lie in extension records.
	HasAttributeList bool

	// Name is the preferred $FILE_NAME (UTF-16LE), Parent the record of its
	// directory; NameRank is 0 when the record holds no name.
	Name     []byte
	Parent   uint64
	NameRank int

	// HasData says the record holds the start of the unnamed data stream,
	// with its size (Size) and the space it takes on the volume (Alloc).
	HasData bool
	Size    int64
	Alloc   int64
}

// nameRank orders the namespaces of a $FILE_NAME: a Win32 name before a
// POSIX one (a hard link), a DOS 8.3 name only when there is no other.
func nameRank(ns byte) int {
	switch ns {
	case nsWin32, nsWin32AndDOS:
		return 3
	case nsPOSIX:
		return 2
	case nsDOS:
		return 1
	}
	return 0
}

// parseRecord reads a record whose fixup is applied. It is false when rec is
// no FILE record.
func parseRecord(rec []byte, number uint64, r *Record) bool {
	*r = Record{Number: number}
	if len(rec) < 48 || le.Uint32(rec) != fileMagic {
		return false
	}
	flags := le.Uint16(rec[0x16:])
	r.InUse = flags&recordInUse != 0
	r.IsDir = flags&recordDirectory != 0
	r.Base = le.Uint64(rec[0x20:]) & 0xFFFFFFFFFFFF

	bytesInUse := min(int(le.Uint32(rec[0x18:])), len(rec))
	off := int(le.Uint16(rec[0x14:]))
	for off+16 <= bytesInUse {
		typ := le.Uint32(rec[off:])
		if typ == typeEnd {
			break
		}
		length := int(le.Uint32(rec[off+4:]))
		if length < 16 || off+length > bytesInUse {
			break
		}
		attr := rec[off : off+length]
		nonResident := attr[8] != 0
		nameLength := attr[9]

		switch {
		case typ == typeAttributeList:
			r.HasAttributeList = true
		case typ == typeFileName && !nonResident:
			if value, ok := residentValue(attr); ok && len(value) >= 0x42 {
				readFileName(value, r)
			}
		case typ == typeData && nameLength == 0:
			readData(attr, nonResident, r)
		}
		off += length
	}
	return true
}

func residentValue(attr []byte) ([]byte, bool) {
	if len(attr) < 0x18 {
		return nil, false
	}
	valueLength := int(le.Uint32(attr[0x10:]))
	valueOffset := int(le.Uint16(attr[0x14:]))
	if valueLength < 0 || valueOffset+valueLength > len(attr) {
		return nil, false
	}
	return attr[valueOffset : valueOffset+valueLength], true
}

func readFileName(v []byte, r *Record) {
	chars := int(v[0x40])
	rank := nameRank(v[0x41])
	if 0x42+chars*2 > len(v) || rank <= r.NameRank {
		return
	}
	r.NameRank = rank
	r.Parent = le.Uint64(v) & 0xFFFFFFFFFFFF
	r.Name = v[0x42 : 0x42+chars*2]
}

// readData reads the sizes of the unnamed data stream. Only its first
// extent (lowest VCN 0) holds them.
func readData(attr []byte, nonResident bool, r *Record) {
	if !nonResident {
		if value, ok := residentValue(attr); ok {
			// the data lives inside the record and takes no clusters
			r.HasData, r.Size, r.Alloc = true, int64(len(value)), 0
		}
		return
	}
	if len(attr) < 0x40 || le.Uint64(attr[0x10:]) != 0 {
		return
	}
	r.HasData = true
	r.Size = int64(le.Uint64(attr[0x30:]))
	r.Alloc = int64(le.Uint64(attr[0x28:]))
	flags := le.Uint16(attr[0x0C:])
	runsOffset := int(le.Uint16(attr[0x20:]))
	if flags&(attrCompressed|attrSparse) != 0 && runsOffset >= 0x48 && len(attr) >= 0x48 {
		// what a compressed or sparse file really occupies
		r.Alloc = int64(le.Uint64(attr[0x40:]))
	}
}

// decodeName turns a UTF-16LE name into a string; an unpaired surrogate
// becomes U+FFFD.
func decodeName(b []byte) string {
	ascii := true
	for i := 1; i < len(b); i += 2 {
		if b[i] != 0 || b[i-1] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		out := make([]byte, len(b)/2)
		for i := range out {
			out[i] = b[2*i]
		}
		return string(out)
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = le.Uint16(b[2*i:])
	}
	return string(utf16.Decode(units))
}

// DataRun is one run of a non-resident attribute; Lcn -1 is a sparse run.
type DataRun struct {
	Lcn    int64
	Length int64
}

// dataPiece is the part of the unnamed data stream one record holds.
type dataPiece struct {
	lowestVcn int64
	runs      []DataRun
	realSize  int64 // only in the piece at VCN 0, -1 elsewhere
}

// eachAttribute calls fn for every attribute of a record.
func eachAttribute(rec []byte, fn func(typ uint32, attr []byte)) {
	if len(rec) < 0x18 {
		return
	}
	bytesInUse := min(int(le.Uint32(rec[0x18:])), len(rec))
	off := int(le.Uint16(rec[0x14:]))
	for off+16 <= bytesInUse {
		typ := le.Uint32(rec[off:])
		if typ == typeEnd {
			break
		}
		length := int(le.Uint32(rec[off+4:]))
		if length < 16 || off+length > bytesInUse {
			break
		}
		fn(typ, rec[off:off+length])
		off += length
	}
}

// readDataRuns returns the pieces of the unnamed data stream in a record.
func readDataRuns(rec []byte) []dataPiece {
	var pieces []dataPiece
	eachAttribute(rec, func(typ uint32, attr []byte) {
		if typ != typeData || attr[9] != 0 || attr[8] == 0 || len(attr) < 0x40 {
			return
		}
		lowest := int64(le.Uint64(attr[0x10:]))
		runsOffset := int(le.Uint16(attr[0x20:]))
		realSize := int64(-1)
		if lowest == 0 {
			realSize = int64(le.Uint64(attr[0x30:]))
		}
		if runsOffset < len(attr) {
			pieces = append(pieces, dataPiece{lowest, decodeRuns(attr[runsOffset:]), realSize})
		}
	})
	return pieces
}

// attributeListDataRecords returns the records named by the $DATA entries of
// a resident $ATTRIBUTE_LIST, other than self: where a fragmented $MFT keeps
// the rest of its runs.
func attributeListDataRecords(rec []byte, self uint64) []uint64 {
	var result []uint64
	eachAttribute(rec, func(typ uint32, attr []byte) {
		if typ != typeAttributeList || attr[8] != 0 {
			return
		}
		list, ok := residentValue(attr)
		if !ok {
			return
		}
		for e := 0; e+0x1A <= len(list); {
			etype := le.Uint32(list[e:])
			elen := int(le.Uint16(list[e+4:]))
			if elen < 0x1A {
				break
			}
			recNo := le.Uint64(list[e+0x10:]) & 0xFFFFFFFFFFFF
			if etype == typeData && list[e+6] == 0 && recNo != self {
				seen := false
				for _, r := range result {
					seen = seen || r == recNo
				}
				if !seen {
					result = append(result, recNo)
				}
			}
			e += elen
		}
	})
	return result
}

// decodeRuns decodes a mapping pairs array.
func decodeRuns(runs []byte) []DataRun {
	var list []DataRun
	lcn := int64(0)
	for p := 0; p < len(runs); {
		header := runs[p]
		if header == 0 {
			break
		}
		lenSize := int(header & 0x0F)
		offSize := int(header >> 4)
		if lenSize == 0 || lenSize > 8 || offSize > 8 || p+1+lenSize+offSize > len(runs) {
			break
		}
		length := int64(0)
		for i := range lenSize {
			length |= int64(runs[p+1+i]) << (8 * i)
		}
		if offSize == 0 {
			list = append(list, DataRun{Lcn: -1, Length: length})
		} else {
			delta := int64(0)
			for i := range offSize {
				delta |= int64(runs[p+1+lenSize+i]) << (8 * i)
			}
			if runs[p+lenSize+offSize]&0x80 != 0 && offSize < 8 {
				delta |= -1 << (8 * offSize) // sign
			}
			lcn += delta
			list = append(list, DataRun{Lcn: lcn, Length: length})
		}
		p += 1 + lenSize + offSize
	}
	return list
}

package mft

import (
	"encoding/binary"
	"unicode/utf16"
)

// The made-up volume of the tests: 512-byte sectors, 4 KiB clusters, 1 KiB
// records.
const (
	testSector    = 512
	testCluster   = 4096
	testRecSize   = 1024
	testRecords   = 32
	testImageSize = 24 * testCluster
)

// The $MFT of the made-up volume lies in three runs (cluster, length).
var testMftRuns = [][2]int64{{4, 2}, {10, 4}, {20, 2}}

// attribute builders

func pad8(b []byte) []byte {
	for len(b)%8 != 0 {
		b = append(b, 0)
	}
	return b
}

func resident(typ uint32, value []byte) []byte {
	a := make([]byte, 0x18, 0x18+len(value)+8)
	binary.LittleEndian.PutUint32(a[0:], typ)
	binary.LittleEndian.PutUint16(a[0x0A:], 0x18)
	binary.LittleEndian.PutUint32(a[0x10:], uint32(len(value)))
	binary.LittleEndian.PutUint16(a[0x14:], 0x18)
	a = pad8(append(a, value...))
	binary.LittleEndian.PutUint32(a[4:], uint32(len(a)))
	return a
}

// nonResident builds an unnamed non-resident attribute. total >= 0 adds the
// total allocated field of a compressed or sparse attribute.
func nonResident(typ uint32, flags uint16, lowestVcn, alloc, real, total int64, runs []byte) []byte {
	header := 0x40
	if total >= 0 {
		header = 0x48
	}
	a := make([]byte, header, header+len(runs)+8)
	binary.LittleEndian.PutUint32(a[0:], typ)
	a[8] = 1
	binary.LittleEndian.PutUint16(a[0x0A:], uint16(header))
	binary.LittleEndian.PutUint16(a[0x0C:], flags)
	binary.LittleEndian.PutUint64(a[0x10:], uint64(lowestVcn))
	binary.LittleEndian.PutUint16(a[0x20:], uint16(header))
	binary.LittleEndian.PutUint64(a[0x28:], uint64(alloc))
	binary.LittleEndian.PutUint64(a[0x30:], uint64(real))
	binary.LittleEndian.PutUint64(a[0x38:], uint64(real))
	if total >= 0 {
		binary.LittleEndian.PutUint64(a[0x40:], uint64(total))
	}
	a = pad8(append(a, runs...))
	binary.LittleEndian.PutUint32(a[4:], uint32(len(a)))
	return a
}

// fileName builds a $FILE_NAME; the parent reference carries a sequence
// number in its high bits, as on a real volume.
func fileName(parent uint64, ns byte, name string) []byte {
	units := utf16.Encode([]rune(name))
	v := make([]byte, 0x42+2*len(units))
	binary.LittleEndian.PutUint64(v, parent|7<<48)
	v[0x40] = byte(len(units))
	v[0x41] = ns
	for i, u := range units {
		binary.LittleEndian.PutUint16(v[0x42+2*i:], u)
	}
	return resident(typeFileName, v)
}

func residentData(size int) []byte {
	return resident(typeData, make([]byte, size))
}

// attrList builds an $ATTRIBUTE_LIST naming the records holding $DATA
// pieces, each starting at its VCN.
func attrList(entries ...[2]uint64) []byte {
	var v []byte
	for _, e := range entries {
		entry := make([]byte, 0x20)
		binary.LittleEndian.PutUint32(entry[0:], typeData)
		binary.LittleEndian.PutUint16(entry[4:], 0x20)
		binary.LittleEndian.PutUint64(entry[0x08:], e[1])
		binary.LittleEndian.PutUint64(entry[0x10:], e[0]|1<<48)
		v = append(v, entry...)
	}
	return resident(typeAttributeList, v)
}

// encodeRuns builds a mapping pairs array; each run is (lcn, length) with
// lcn -1 for a sparse run.
func encodeRuns(runs ...[2]int64) []byte {
	var b []byte
	prev := int64(0)
	for _, r := range runs {
		lenBytes := intBytes(r[1], false)
		if r[0] < 0 {
			b = append(b, byte(len(lenBytes)))
			b = append(b, lenBytes...)
			continue
		}
		offBytes := intBytes(r[0]-prev, true)
		prev = r[0]
		b = append(b, byte(len(lenBytes))|byte(len(offBytes))<<4)
		b = append(b, lenBytes...)
		b = append(b, offBytes...)
	}
	return append(b, 0)
}

// intBytes returns v in as few little-endian bytes as hold it (signed when
// signed is set).
func intBytes(v int64, signed bool) []byte {
	var b []byte
	for {
		b = append(b, byte(v))
		v >>= 8
		last := b[len(b)-1]
		if signed {
			if (v == 0 && last&0x80 == 0) || (v == -1 && last&0x80 != 0) {
				return b
			}
		} else if v == 0 {
			return b
		}
	}
}

// record builds a record with its fixups applied backwards (as it lies on
// disk). torn makes the second sector not match.
type record struct {
	number uint32
	flags  uint16
	base   uint64
	attrs  [][]byte
	torn   bool
}

func (r record) bytes() []byte {
	b := make([]byte, testRecSize)
	binary.LittleEndian.PutUint32(b[0:], fileMagic)
	binary.LittleEndian.PutUint16(b[4:], 0x30)
	binary.LittleEndian.PutUint16(b[6:], testRecSize/testSector+1)
	binary.LittleEndian.PutUint16(b[0x14:], 0x38)
	binary.LittleEndian.PutUint16(b[0x16:], r.flags)
	binary.LittleEndian.PutUint32(b[0x1C:], testRecSize)
	if r.base != 0 {
		binary.LittleEndian.PutUint64(b[0x20:], r.base|1<<48)
	}
	off := 0x38
	for _, a := range r.attrs {
		copy(b[off:], a)
		off += len(a)
	}
	binary.LittleEndian.PutUint32(b[off:], typeEnd)
	off += 8
	binary.LittleEndian.PutUint32(b[0x18:], uint32(off))

	// update sequence: the last two bytes of every sector move into the
	// array, and the sequence number takes their place
	usn := uint16(0x0101)
	binary.LittleEndian.PutUint16(b[0x30:], usn)
	for i := 1; i <= testRecSize/testSector; i++ {
		pos := i*testSector - 2
		copy(b[0x30+2*i:], b[pos:pos+2])
		binary.LittleEndian.PutUint16(b[pos:], usn)
	}
	if r.torn {
		binary.LittleEndian.PutUint16(b[2*testSector-2:], usn+1)
	}
	return b
}

// buildImage lays out a volume whose $MFT holds records. With splitMft the
// $MFT's own record keeps only its first run and names extension record 7
// for the rest in an $ATTRIBUTE_LIST, as a fragmented $MFT does.
func buildImage(records []record, splitMft bool) []byte {
	img := make([]byte, testImageSize)
	boot := img[:512]
	copy(boot[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[0x0B:], testSector)
	boot[0x0D] = testCluster / testSector
	binary.LittleEndian.PutUint64(boot[0x28:], testImageSize/testSector)
	binary.LittleEndian.PutUint64(boot[0x30:], uint64(testMftRuns[0][0]))
	boot[0x40] = 0xF6 // 2^10 bytes per record

	mftSize := int64(testRecords * testRecSize)
	var all []record
	if splitMft {
		first := testMftRuns[0]
		all = append(all,
			record{number: 0, flags: recordInUse, attrs: [][]byte{
				attrList([2]uint64{0, 0}, [2]uint64{7, uint64(first[1])}),
				nonResident(typeData, 0, 0, mftSize, mftSize, -1, encodeRuns([2]int64{first[0], first[1]})),
			}},
			record{number: 7, flags: recordInUse, base: 0, attrs: [][]byte{
				nonResident(typeData, 0, first[1], 0, 0, -1, encodeRuns(
					[2]int64{testMftRuns[1][0], testMftRuns[1][1]},
					[2]int64{testMftRuns[2][0], testMftRuns[2][1]})),
			}})
	} else {
		runs := make([][2]int64, len(testMftRuns))
		copy(runs, testMftRuns)
		all = append(all, record{number: 0, flags: recordInUse, attrs: [][]byte{
			nonResident(typeData, 0, 0, mftSize, mftSize, -1, encodeRuns(runs...)),
		}})
	}
	all = append(all, records...)

	for _, r := range all {
		vpos := int64(r.number) * testRecSize
		vcn := vpos / testCluster
		start := int64(0)
		for _, run := range testMftRuns {
			if vcn < start+run[1] {
				phys := (run[0]+vcn-start)*testCluster + vpos%testCluster
				copy(img[phys:], r.bytes())
				break
			}
			start += run[1]
		}
	}
	return img
}

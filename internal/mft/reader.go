package mft

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"unsafe"
)

// chunkBytes is how much of the $MFT is read at once; a variable so the
// tests can read in small chunks.
var chunkBytes = 8 << 20

// buffers is how many chunks are in flight: one being read while the others
// are parsed.
const buffers = 3

// Reader reads every record of a volume's $MFT. It only reads.
type Reader struct {
	src         io.ReaderAt
	boot        Boot
	extents     []extent
	recordCount uint64
}

// extent is a run of the $MFT's data with the VCN it starts at.
type extent struct {
	vcn int64
	run DataRun
}

// NewReader reads the boot sector of the volume src and the $MFT's own
// record. It fails when src holds no NTFS volume.
func NewReader(src io.ReaderAt) (*Reader, error) {
	first := make([]byte, 4096)
	n, err := src.ReadAt(first, 0)
	if n < 512 {
		if err == nil || errors.Is(err, io.EOF) {
			err = errNotNTFS
		}
		return nil, err
	}
	boot, err := parseBoot(first[:n])
	if err != nil {
		return nil, err
	}
	r := &Reader{src: src, boot: boot}

	recSize := boot.RecordSize
	rec0 := make([]byte, recSize)
	if err := r.readAligned(boot.MftLcn*int64(boot.ClusterSize), rec0); err != nil {
		return nil, fmt.Errorf("reading the file table's own record: %w", err)
	}
	if !applyFixup(rec0, boot.BytesPerSector) {
		return nil, errors.New("the first record of the file table is damaged")
	}
	pieces := readDataRuns(rec0)
	realSize := int64(-1)
	for _, p := range pieces {
		if p.lowestVcn == 0 {
			realSize = p.realSize
		}
	}
	if realSize <= 0 {
		return nil, errors.New("the file table has no data runs")
	}
	r.setExtents(pieces)

	// A very fragmented $MFT keeps more runs in extension records listed in
	// its $ATTRIBUTE_LIST.
	for _, extra := range attributeListDataRecords(rec0, 0) {
		buf := make([]byte, recSize)
		n, err := r.readVirtual(int64(extra)*int64(recSize), buf)
		if err != nil || n < recSize || !applyFixup(buf, boot.BytesPerSector) {
			continue
		}
		for _, p := range readDataRuns(buf) {
			if p.lowestVcn != 0 {
				pieces = append(pieces, p)
			}
		}
		r.setExtents(pieces)
	}
	r.recordCount = uint64(realSize) / uint64(recSize)
	return r, nil
}

// Boot returns the facts of the volume's boot sector.
func (r *Reader) Boot() Boot { return r.boot }

// RecordCount is the number of records in the $MFT.
func (r *Reader) RecordCount() uint64 { return r.recordCount }

func (r *Reader) setExtents(pieces []dataPiece) {
	sorted := slices.Clone(pieces)
	slices.SortStableFunc(sorted, func(a, b dataPiece) int {
		switch {
		case a.lowestVcn < b.lowestVcn:
			return -1
		case a.lowestVcn > b.lowestVcn:
			return 1
		}
		return 0
	})
	r.extents = r.extents[:0]
	for _, p := range sorted {
		vcn := p.lowestVcn
		for _, run := range p.runs {
			r.extents = append(r.extents, extent{vcn, run})
			vcn += run.Length
		}
	}
}

// chunk is a part of the $MFT read into a buffer.
type chunk struct {
	buf   []byte
	n     int
	first uint64
	err   error
}

// ReadAll calls fn for every record that parses, in use or not. The same
// Record is passed every time and is valid only during the call. While
// records are parsed the next chunk is already being read.
func (r *Reader) ReadAll(fn func(rec *Record)) error {
	recSize := r.boot.RecordSize
	total := int64(r.recordCount) * int64(recSize)
	size := chunkBytes - chunkBytes%recSize

	free := make(chan []byte, buffers)
	for range buffers {
		free <- alignedBuffer(size)
	}
	full := make(chan chunk, buffers)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(full)
		for pos := int64(0); pos < total; pos += int64(size) {
			var buf []byte
			select {
			case buf = <-free:
			case <-done:
				return
			}
			want := int(min(int64(size), total-pos))
			n, err := r.readVirtual(pos, buf[:want])
			select {
			case full <- chunk{buf, n, uint64(pos / int64(recSize)), err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var rec Record
	for c := range full {
		if c.err != nil {
			return fmt.Errorf("reading the file table: %w", c.err)
		}
		for i := range c.n / recSize {
			b := c.buf[i*recSize : (i+1)*recSize]
			if !applyFixup(b, r.boot.BytesPerSector) {
				continue
			}
			if parseRecord(b, c.first+uint64(i), &rec) {
				fn(&rec)
			}
		}
		free <- c.buf
	}
	return nil
}

// readVirtual reads bytes of the $MFT's data stream (VCN space) into dest;
// sparse parts read as zero. It returns how much of dest lies inside the
// stream.
func (r *Reader) readVirtual(vpos int64, dest []byte) (int, error) {
	cluster := int64(r.boot.ClusterSize)
	done := 0
	for done < len(dest) {
		at := vpos + int64(done)
		vcn := at / cluster
		inCluster := at % cluster
		idx := r.findExtent(vcn)
		if idx < 0 {
			break
		}
		e := r.extents[idx]
		runBytesLeft := (e.vcn+e.run.Length-vcn)*cluster - inCluster
		n := int(min(int64(len(dest)-done), runBytesLeft))
		part := dest[done : done+n]
		if e.run.Lcn < 0 {
			clear(part)
		} else {
			physical := (e.run.Lcn+(vcn-e.vcn))*cluster + inCluster
			if err := r.readAligned(physical, part); err != nil {
				return done, err
			}
		}
		done += n
	}
	return done, nil
}

func (r *Reader) findExtent(vcn int64) int {
	lo, hi := 0, len(r.extents)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		e := r.extents[mid]
		switch {
		case vcn < e.vcn:
			hi = mid - 1
		case vcn >= e.vcn+e.run.Length:
			lo = mid + 1
		default:
			return mid
		}
	}
	return -1
}

// readAligned reads dest from offset. Raw volume reads must start and end on
// sector boundaries, so a read that does not is widened. What lies past the
// end of the volume reads as zero.
func (r *Reader) readAligned(offset int64, dest []byte) error {
	sector := int64(r.boot.BytesPerSector)
	start := offset - offset%sector
	end := offset + int64(len(dest))
	if end%sector != 0 {
		end += sector - end%sector
	}
	if start == offset && end == offset+int64(len(dest)) {
		return r.readFull(dest, offset)
	}
	tmp := make([]byte, end-start)
	if err := r.readFull(tmp, start); err != nil {
		return err
	}
	copy(dest, tmp[offset-start:])
	return nil
}

// ioAlign is the alignment in memory an unbuffered volume read needs: a
// page, which is a whole number of sectors on every disk.
const ioAlign = 4096

// alignedBuffer returns n bytes starting on an ioAlign boundary. Go does not
// move what it allocates, so the alignment holds.
func alignedBuffer(n int) []byte {
	b := make([]byte, n+ioAlign)
	off := 0
	if rem := int(uintptr(unsafe.Pointer(unsafe.SliceData(b))) % ioAlign); rem != 0 {
		off = ioAlign - rem
	}
	return b[off : off+n : off+n]
}

func isAligned(p []byte) bool {
	return uintptr(unsafe.Pointer(unsafe.SliceData(p)))%ioAlign == 0
}

func (r *Reader) readFull(dest []byte, offset int64) error {
	n, err := r.src.ReadAt(dest, offset)
	if n < len(dest) {
		clear(dest[n:])
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

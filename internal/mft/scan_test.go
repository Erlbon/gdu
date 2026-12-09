package mft

import (
	"bytes"
	"errors"
	"testing"

	"github.com/dundee/gdu/v6/internal/lean"
)

const (
	mib = 1 << 20
	kib = 1 << 10
)

// testVolume holds a small tree:
//
//	\list.bin      2 MiB, its $DATA in extension record 23
//	\sparse.vhd    4 MiB, 1 MiB allocated, its $DATA in extension record 24 (read before the base)
//	\Users\comp.dat  2 MiB compressed into 512 KiB
//	\Users\erlend\big.bin   3 MiB (+4 KiB allocated)
//	\Users\erlend\small.txt 100 bytes, resident
//	\Users\erlend\link1     10 bytes, a hard link also named \link2
//
// and what must be left out: a metadata file, a deleted file, a torn
// record, and a file in a deleted directory.
func testVolume() []record {
	root := uint64(rootRecord)
	return []record{
		{number: 3, flags: recordInUse, attrs: [][]byte{fileName(root, nsWin32AndDOS, "$Volume"), residentData(0)}},
		{number: 5, flags: recordInUse | recordDirectory, attrs: [][]byte{fileName(root, nsWin32AndDOS, ".")}},
		{number: 16, flags: recordInUse | recordDirectory, attrs: [][]byte{
			fileName(root, nsDOS, "USERS~1"), fileName(root, nsWin32, "Users"),
		}},
		{number: 17, flags: recordInUse | recordDirectory, attrs: [][]byte{fileName(16, nsWin32AndDOS, "erlend")}},
		{number: 18, flags: recordInUse, attrs: [][]byte{
			fileName(17, nsWin32AndDOS, "big.bin"),
			nonResident(typeData, 0, 0, 3*mib+4*kib, 3*mib, -1, encodeRuns([2]int64{100, 769})),
		}},
		{number: 19, flags: recordInUse, attrs: [][]byte{fileName(17, nsWin32AndDOS, "small.txt"), residentData(100)}},
		{number: 20, flags: recordInUse, attrs: [][]byte{
			fileName(17, nsWin32AndDOS, "link1"), fileName(root, nsPOSIX, "link2"), residentData(10),
		}},
		{number: 21, flags: 0, attrs: [][]byte{
			fileName(17, nsWin32AndDOS, "deleted.bin"),
			nonResident(typeData, 0, 0, 5*mib, 5*mib, -1, encodeRuns([2]int64{100, 1280})),
		}},
		{number: 22, flags: recordInUse, attrs: [][]byte{
			attrList([2]uint64{22, 0}, [2]uint64{23, 0}), fileName(root, nsWin32AndDOS, "list.bin"),
		}},
		{number: 23, flags: recordInUse, base: 22, attrs: [][]byte{
			nonResident(typeData, 0, 0, 2*mib, 2*mib, -1, encodeRuns([2]int64{200, 512})),
		}},
		{number: 24, flags: recordInUse, base: 25, attrs: [][]byte{
			nonResident(typeData, attrSparse, 0, 4*mib, 4*mib, 1*mib, encodeRuns([2]int64{-1, 768}, [2]int64{300, 256})),
		}},
		{number: 25, flags: recordInUse, attrs: [][]byte{
			attrList([2]uint64{25, 0}, [2]uint64{24, 0}), fileName(root, nsWin32AndDOS, "sparse.vhd"),
		}},
		{number: 26, flags: recordInUse, attrs: [][]byte{
			fileName(27, nsWin32AndDOS, "orphan.bin"),
			nonResident(typeData, 0, 0, 6*mib, 6*mib, -1, encodeRuns([2]int64{400, 1536})),
		}},
		{number: 27, flags: recordDirectory, attrs: [][]byte{fileName(root, nsWin32AndDOS, "gone")}},
		{number: 29, flags: recordInUse, attrs: [][]byte{
			fileName(16, nsWin32AndDOS, "comp.dat"),
			nonResident(typeData, attrCompressed, 0, 2*mib, 2*mib, 512*kib, encodeRuns([2]int64{500, 128})),
		}},
		{number: 30, flags: recordInUse, torn: true, attrs: [][]byte{
			fileName(root, nsWin32AndDOS, "torn.bin"),
			nonResident(typeData, 0, 0, 7*mib, 7*mib, -1, encodeRuns([2]int64{600, 1792})),
		}},
	}
}

func scanTest(t *testing.T, splitMft bool, opts lean.Options) *Tree {
	t.Helper()
	tree, _ := scanTypes(t, splitMft, opts)
	return tree
}

func scanTypes(t *testing.T, splitMft bool, opts lean.Options) (*Tree, map[string]lean.TypeTotal) {
	t.Helper()
	types := lean.NewTypes()
	tree, err := Scan(bytes.NewReader(buildImage(testVolume(), splitMft)), opts, types)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	tree.CountTypes(tree.Root)
	lean.Finish(tree.Root)
	return tree, typeMap(types)
}

func typeMap(types *lean.Types) map[string]lean.TypeTotal {
	m := map[string]lean.TypeTotal{}
	for _, tt := range types.Top(50) {
		m[tt.Ext] = tt
	}
	return m
}

func TestScanCountsTypes(t *testing.T) {
	_, types := scanTypes(t, false, lean.Options{MinFileSize: mib})
	want := map[string]lean.TypeTotal{
		".bin": {Ext: ".bin", Dsize: 3*mib + 4*kib + 2*mib, Count: 2},
		".vhd": {Ext: ".vhd", Dsize: mib, Count: 1},
		".dat": {Ext: ".dat", Dsize: 512 * kib, Count: 1},
		".txt": {Ext: ".txt", Dsize: 0, Count: 1},
		"":     {Ext: "", Dsize: 0, Count: 1},
	}
	if len(types) != len(want) {
		t.Errorf("types %v, want %v", types, want)
	}
	for k, v := range want {
		if types[k] != v {
			t.Errorf("type %q: %+v, want %+v", k, types[k], v)
		}
	}
}

func TestCountTypesOfAPart(t *testing.T) {
	types := lean.NewTypes()
	tree, err := Scan(bytes.NewReader(buildImage(testVolume(), true)), lean.Options{MinFileSize: mib}, types)
	if err != nil {
		t.Fatal(err)
	}
	tree.CountTypes(Find(tree.Root, "Users"))
	got := typeMap(types)
	// big.bin, small.txt and link1 in erlend, comp.dat in Users; not the
	// files of the root
	if len(got) != 4 || got[".bin"].Count != 1 || got[".dat"].Count != 1 || got[".txt"].Count != 1 || got[""].Count != 1 {
		t.Errorf("types of Users %v", got)
	}
}

func fileNames(d *lean.Dir) []string {
	var names []string
	for _, f := range d.Files {
		names = append(names, f.Name)
	}
	return names
}

func TestScanBuildsTheTree(t *testing.T) {
	for _, split := range []bool{false, true} {
		for _, chunk := range []int{8 << 20, 4096} {
			saved := chunkBytes
			chunkBytes = chunk
			tree := scanTest(t, split, lean.Options{MinFileSize: mib})
			chunkBytes = saved

			root := tree.Root
			// every record built but the torn one, $MFT's extension
			// record 7 with split
			wantRecords, wantInUse := uint64(16), uint64(14)
			if split {
				wantRecords, wantInUse = 17, 15
			}
			if tree.Records != wantRecords || tree.InUse != wantInUse {
				t.Errorf("split %v chunk %d: %d records read, %d in use, want %d and %d",
					split, chunk, tree.Records, tree.InUse, wantRecords, wantInUse)
			}
			if got := fileNames(root); len(got) != 2 || got[0] != "list.bin" || got[1] != "sparse.vhd" {
				t.Errorf("split %v chunk %d: root files %v, want [list.bin sparse.vhd]", split, chunk, got)
			}
			if len(root.Dirs) != 1 || root.Dirs[0].Name != "Users" {
				t.Fatalf("split %v chunk %d: root dirs %+v, want only Users", split, chunk, root.Dirs)
			}
			users := root.Dirs[0]
			if got := fileNames(users); len(got) != 1 || got[0] != "comp.dat" || users.Files[0].Dsize != 512*kib {
				t.Errorf("split %v chunk %d: Users files %+v", split, chunk, users.Files)
			}
			erlend := Find(root, `users\ERLEND`)
			if erlend == nil {
				t.Fatalf("split %v chunk %d: Users\\erlend not found", split, chunk)
			}
			if got := fileNames(erlend); len(got) != 1 || got[0] != "big.bin" {
				t.Errorf("split %v chunk %d: erlend files %v, want [big.bin]", split, chunk, got)
			}
			if erlend.Small != (lean.Lump{Asize: 110, Dsize: 0, Count: 2}) {
				t.Errorf("split %v chunk %d: erlend small files %+v", split, chunk, erlend.Small)
			}

			wantAsize := int64(2*mib + 4*mib + 2*mib + 3*mib + 110)
			wantDsize := int64(2*mib + 1*mib + 512*kib + 3*mib + 4*kib)
			if root.Asize != wantAsize || root.Dsize != wantDsize || root.Count != 6 {
				t.Errorf("split %v chunk %d: root totals asize %d dsize %d count %d, want %d %d 6",
					split, chunk, root.Asize, root.Dsize, root.Count, wantAsize, wantDsize)
			}
			// root, Users, erlend and the six files
			if root.Items != 9 {
				t.Errorf("split %v chunk %d: root items %d, want 9", split, chunk, root.Items)
			}
		}
	}
}

func TestScanKeepsEveryFileWithoutThreshold(t *testing.T) {
	tree := scanTest(t, false, lean.Options{})
	erlend := Find(tree.Root, `Users\erlend`)
	if got := fileNames(erlend); len(got) != 3 {
		t.Errorf("erlend files %v, want all three", got)
	}
	if erlend.Small.Count != 0 {
		t.Errorf("erlend lumps %d files, want none", erlend.Small.Count)
	}
}

func TestFindMissing(t *testing.T) {
	tree := scanTest(t, false, lean.Options{MinFileSize: mib})
	if d := Find(tree.Root, `Users\nobody`); d != nil {
		t.Errorf("found %q", d.Name)
	}
	if d := Find(tree.Root, ""); d != tree.Root {
		t.Error("the empty path is not the root")
	}
}

func TestNotNTFS(t *testing.T) {
	img := buildImage(testVolume(), false)
	copy(img[3:], "EXFAT   ")
	if _, err := Scan(bytes.NewReader(img), lean.Options{}, nil); !errors.Is(err, errNotNTFS) {
		t.Errorf("got %v, want %v", err, errNotNTFS)
	}
	if _, err := Scan(bytes.NewReader(make([]byte, 100)), lean.Options{}, nil); !errors.Is(err, errNotNTFS) {
		t.Errorf("short volume: got %v, want %v", err, errNotNTFS)
	}
}

func TestDamagedMftRecord(t *testing.T) {
	img := buildImage(testVolume(), false)
	// break the fixup of the $MFT's own record
	phys := testMftRuns[0][0] * testCluster
	img[phys+testSector-1] ^= 0xFF
	if _, err := Scan(bytes.NewReader(img), lean.Options{}, nil); err == nil {
		t.Error("a damaged $MFT record was read")
	}
}

func TestDecodeRunsRoundTrip(t *testing.T) {
	runs := [][2]int64{{1000, 16}, {-1, 8}, {200, 70000}, {5000000000, 1}}
	got := decodeRuns(encodeRuns(runs...))
	if len(got) != len(runs) {
		t.Fatalf("got %d runs, want %d", len(got), len(runs))
	}
	for i, r := range runs {
		if got[i].Lcn != r[0] || got[i].Length != r[1] {
			t.Errorf("run %d: got %+v, want %v", i, got[i], r)
		}
	}
}

func TestDecodeName(t *testing.T) {
	for _, name := range []string{"plain.txt", "Bjørnstjerne", "日本語", "emoji😀"} {
		v := fileName(0, nsWin32, name)
		value, _ := residentValue(v)
		if got := decodeName(value[0x42:]); got != name {
			t.Errorf("got %q, want %q", got, name)
		}
	}
	// an unpaired surrogate becomes U+FFFD
	if got := decodeName([]byte{0x00, 0xD8, 'a', 0}); got != "�a" {
		t.Errorf("got %q", got)
	}
}

func TestAlignedBuffer(t *testing.T) {
	for _, n := range []int{1, 512, 4096, 8 << 20} {
		b := alignedBuffer(n)
		if len(b) != n || cap(b) != n || !isAligned(b) {
			t.Errorf("alignedBuffer(%d): len %d cap %d aligned %v", n, len(b), cap(b), isAligned(b))
		}
	}
}

func TestParseBoot(t *testing.T) {
	img := buildImage(nil, false)
	boot, err := parseBoot(img[:512])
	if err != nil {
		t.Fatal(err)
	}
	want := Boot{BytesPerSector: testSector, ClusterSize: testCluster, MftLcn: 4, RecordSize: testRecSize}
	if boot != want {
		t.Errorf("got %+v, want %+v", boot, want)
	}
	img[0x0B] = 3 // 515 bytes per sector
	if _, err := parseBoot(img[:512]); err == nil {
		t.Error("a bad sector size was accepted")
	}
}

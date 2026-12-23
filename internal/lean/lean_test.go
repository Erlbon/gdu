package lean_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dundee/gdu/v6/internal/lean"
	"github.com/dundee/gdu/v6/pkg/analyze"
)

const mib = 1 << 20

// sampleTree is a finished tree: top with a big file, two small ones and
// the directory sub holding one big file and one small one.
func sampleTree() *lean.Dir {
	opts := lean.Options{MinFileSize: mib}
	top := &lean.Dir{Name: "top"}
	top.Add(opts, func() string { return "big.iso" }, 3*mib, 3*mib)
	top.Add(opts, func() string { t := "never asked"; panic(t) }, 100, 4096)
	top.Add(opts, func() string { panic("never asked") }, 200, 4096)
	sub := &lean.Dir{Name: `quote " and ' marks`}
	sub.Add(opts, func() string { return "video.mp4" }, 2*mib, 2*mib+4096)
	sub.Add(opts, func() string { panic("never asked") }, mib-1, mib-1)
	top.Dirs = append(top.Dirs, sub)
	lean.Finish(top)
	return top
}

func TestAddLumpsSmallFiles(t *testing.T) {
	top := sampleTree()
	if len(top.Files) != 1 || top.Files[0].Name != "big.iso" {
		t.Errorf("files %+v, want only big.iso", top.Files)
	}
	if top.Small != (lean.Lump{Asize: 300, Dsize: 8192, Count: 2}) {
		t.Errorf("lump %+v", top.Small)
	}
	if top.Asize != 3*mib+300+2*mib+mib-1 || top.Dsize != 3*mib+8192+2*mib+4096+mib-1 {
		t.Errorf("totals asize %d dsize %d", top.Asize, top.Dsize)
	}
	if top.Count != 5 || top.Dirs[0].Count != 2 {
		t.Errorf("counts %d and %d, want 5 and 2", top.Count, top.Dirs[0].Count)
	}
	// top, sub and the five files
	if top.Items != 7 {
		t.Errorf("items %d, want 7", top.Items)
	}
}

func TestFinishSortsLargestFirst(t *testing.T) {
	opts := lean.Options{}
	d := &lean.Dir{}
	for _, f := range []struct {
		name string
		size int64
	}{{"b", 10}, {"a", 30}, {"c", 30}, {"d", 20}} {
		d.Add(opts, func() string { return f.name }, f.size, f.size)
	}
	lean.Finish(d)
	var got []string
	for _, f := range d.Files {
		got = append(got, f.Name)
	}
	if strings.Join(got, ",") != "a,c,d,b" {
		t.Errorf("order %v, want a,c,d,b", got)
	}
}

func TestWriteJSONIsReadByStockTools(t *testing.T) {
	var buf bytes.Buffer
	if err := lean.WriteJSON(&buf, sampleTree(), `C:\scan`, lean.Header{Progver: "test", Timestamp: 42, Source: "walk"}); err != nil {
		t.Fatal(err)
	}

	// any JSON reader: the ncdu layout and the lump entry as specified
	var data []any
	if err := json.Unmarshal(buf.Bytes(), &data); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	if len(data) != 4 || data[0] != float64(1) || data[1] != float64(2) {
		t.Fatalf("top level %v", data[:min(len(data), 2)])
	}
	meta := data[2].(map[string]any)
	if meta["progname"] != "gdu" || meta["ianitor_source"] != "walk" {
		t.Errorf("meta %v", meta)
	}
	root := data[3].([]any)
	header := root[0].(map[string]any)
	if header["name"] != `C:\scan` || header["count"] != float64(5) {
		t.Errorf("root header %v", header)
	}
	lump := root[1].(map[string]any)
	want := map[string]any{"name": "<small files>", "asize": float64(300), "dsize": float64(8192), "ianitor_lump": true, "count": float64(2)}
	if len(lump) != len(want) {
		t.Errorf("lump %v, want %v", lump, want)
	}
	for k, v := range want {
		if lump[k] != v {
			t.Errorf("lump %s = %v, want %v", k, lump[k], v)
		}
	}
	if !strings.Contains(buf.String(), `"name":"<small files>"`) {
		t.Error("the lump name is escaped")
	}

	// gdu's own reader
	dir, err := analyze.ReadAnalysis(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("gdu does not read it: %v", err)
	}
	top := sampleTree()
	if dir.GetSize() != top.Asize || dir.GetUsage() != top.Dsize {
		t.Errorf("gdu reads asize %d dsize %d, want %d %d", dir.GetSize(), dir.GetUsage(), top.Asize, top.Dsize)
	}
	if dir.GetName() != `C:\scan` {
		t.Errorf("gdu reads the root as %q", dir.GetName())
	}
	var subName string
	for _, item := range dir.Files {
		if item.IsDir() {
			subName = item.GetName()
		}
	}
	if subName != `quote " and ' marks` {
		t.Errorf("gdu reads the directory name as %q", subName)
	}
}

func TestWriteJSONEscapes(t *testing.T) {
	d := &lean.Dir{}
	names := []string{`back\slash`, "tab\there", "nl\nx", "ctl\x01", "bad\xffutf8", "sep\u2028", "ünïcødé"}
	for _, n := range names {
		d.Add(lean.Options{}, func() string { return n }, 1, 1)
	}
	lean.Finish(d)
	var buf bytes.Buffer
	if err := lean.WriteJSON(&buf, d, "root", lean.Header{}); err != nil {
		t.Fatal(err)
	}
	var data []any
	if err := json.Unmarshal(buf.Bytes(), &data); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	got := map[string]bool{}
	for _, e := range data[3].([]any)[1:] {
		got[e.(map[string]any)["name"].(string)] = true
	}
	for _, n := range names {
		want := strings.ToValidUTF8(n, "\uFFFD")
		if !got[want] {
			t.Errorf("name %q not read back (got %v)", want, got)
		}
	}
}

func TestWalk(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, size int64) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	write("big.bin", 2*mib)
	write("a.txt", 10)
	write("sub/b.txt", 20)
	write("sub/deeper/c.bin", mib)
	write("skipped/huge.bin", 3*mib)
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	ignore := func(name, _ string) bool { return name == "skipped" }
	types := lean.NewTypes()
	var counted atomic.Int64
	d, err := lean.Walk(root, lean.Options{MinFileSize: mib}, ignore, types, &counted)
	if err != nil {
		t.Fatal(err)
	}
	lean.Finish(d)
	if counted.Load() != d.Dsize {
		t.Errorf("counted %d, want the whole tree's %d", counted.Load(), d.Dsize)
	}

	gotTypes := map[string]int64{}
	for _, tt := range types.Top(50) {
		gotTypes[tt.Ext] = tt.Count
	}
	if len(gotTypes) != 2 || gotTypes[".bin"] != 2 || gotTypes[".txt"] != 2 {
		t.Errorf("types %v, want .bin 2 and .txt 2 (the ignored folder left out)", gotTypes)
	}

	if d.Asize != 2*mib+10+20+mib || d.Count != 4 {
		t.Errorf("asize %d count %d", d.Asize, d.Count)
	}
	if len(d.Files) != 1 || d.Files[0].Name != "big.bin" || d.Small.Count != 1 {
		t.Errorf("top files %+v lump %+v", d.Files, d.Small)
	}
	names := map[string]*lean.Dir{}
	for _, sub := range d.Dirs {
		names[sub.Name] = sub
	}
	if _, ok := names["skipped"]; ok || names["empty"] == nil || names["sub"] == nil {
		t.Fatalf("dirs %v", names)
	}
	sub := names["sub"]
	if sub.Count != 2 || len(sub.Dirs) != 1 || len(sub.Dirs[0].Files) != 1 || sub.Dirs[0].Files[0].Name != "c.bin" {
		t.Errorf("sub %+v", sub)
	}
}

func TestWalkMissingRoot(t *testing.T) {
	if _, err := lean.Walk(filepath.Join(t.TempDir(), "missing"), lean.Options{}, nil, nil, new(atomic.Int64)); err == nil {
		t.Error("a missing root was walked")
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "1048576": mib, "1M": mib, "1MiB": mib, "1mb": mib, "512K": 512 << 10, "2G": 2 << 30, " 3 KiB ": 3 << 10,
	} {
		got, err := lean.ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "1X", "M", "99999999999T"} {
		if _, err := lean.ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) accepted", in)
		}
	}
}

package lean_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/dundee/gdu/v6/internal/lean"
)

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

func TestTypesByExtension(t *testing.T) {
	names := []struct {
		name string
		want string
	}{
		{"movie.MP4", ".mp4"},
		{"clip.mp4", ".mp4"},
		{"archive.tar.gz", ".gz"},
		{"README", lean.NoExtension},
		{".bashrc", ".bashrc"},
		{"Ångström.ÄBC", ".äbc"},
		{"backup.2026-12-09_120000_full", lean.OtherTypes},
	}
	for _, utf := range []bool{false, true} {
		types := lean.NewTypes()
		for _, n := range names {
			if utf {
				types.AddUTF16Name(utf16le(n.name), 10)
			} else {
				types.AddName(n.name, 10)
			}
		}
		got := map[string]lean.TypeTotal{}
		for _, tt := range types.Top(50) {
			got[tt.Ext] = tt
		}
		for _, n := range names {
			if got[n.want].Count == 0 {
				t.Errorf("utf16 %v: %q not counted under %q (got %v)", utf, n.name, n.want, got)
			}
		}
		if got[".mp4"] != (lean.TypeTotal{Ext: ".mp4", Dsize: 20, Count: 2}) {
			t.Errorf("utf16 %v: .mp4 %+v", utf, got[".mp4"])
		}
	}
}

func TestTypesTopSumsTheRest(t *testing.T) {
	types := lean.NewTypes()
	for i, ext := range []string{"a", "b", "c", "d"} {
		for range i + 1 {
			types.AddName("f."+ext, int64(100*(i+1)))
		}
	}
	types.AddName("x.this-is-far-too-long", 7)
	top := types.Top(2)
	if len(top) != 3 || top[0].Ext != ".d" || top[1].Ext != ".c" || top[2].Ext != lean.OtherTypes {
		t.Fatalf("top %+v", top)
	}
	// .b twice 200, .a once 100, and the long one
	if top[2].Dsize != 2*200+100+7 || top[2].Count != 4 {
		t.Errorf("rest %+v", top[2])
	}
}

func TestTypesMerge(t *testing.T) {
	a, b := lean.NewTypes(), lean.NewTypes()
	a.AddName("x.iso", 5)
	b.AddName("y.ISO", 6)
	b.AddName("z.txt", 1)
	a.Merge(b)
	top := a.Top(50)
	if len(top) != 2 || top[0] != (lean.TypeTotal{Ext: ".iso", Dsize: 11, Count: 2}) {
		t.Errorf("merged %+v", top)
	}
}

func TestWriteJSONTypes(t *testing.T) {
	types := lean.NewTypes()
	types.AddName("a.mp4", 300)
	types.AddName("b", 5)
	d := &lean.Dir{}
	lean.Finish(d)
	var buf bytes.Buffer
	if err := lean.WriteJSON(&buf, d, "r", lean.Header{Types: types.Top(50)}); err != nil {
		t.Fatal(err)
	}
	var data []any
	if err := json.Unmarshal(buf.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	got := data[2].(map[string]any)["ianitor_types"].(map[string]any)
	if len(got) != 2 || got[".mp4"].([]any)[0] != float64(300) || got[""].([]any)[1] != float64(1) {
		t.Errorf("ianitor_types %v", got)
	}
	if !strings.Contains(buf.String(), `"ianitor_types":{".mp4":[300,1],"":[5,1]}`) {
		t.Errorf("meta %s", strings.SplitN(buf.String(), "\n", 2)[0])
	}
}

func TestFoldPutsSmallFoldersIntoTheLump(t *testing.T) {
	opts := lean.Options{MinFileSize: mib}
	top := &lean.Dir{Name: "top"}
	top.Add(opts, func() string { panic("small") }, 10, 10)
	small := &lean.Dir{Name: "small"}
	small.Add(opts, func() string { panic("small") }, 100, 100)
	small.Add(opts, func() string { panic("small") }, 200, 200)
	tiny := &lean.Dir{Name: "tiny"}
	tiny.Add(opts, func() string { panic("small") }, 1, 1)
	small.Dirs = append(small.Dirs, tiny)
	big := &lean.Dir{Name: "big"}
	big.Add(opts, func() string { return "big.iso" }, 2*mib, 2*mib)
	big.Dirs = append(big.Dirs, &lean.Dir{Name: "nested-small"})
	big.Dirs[0].Add(opts, func() string { panic("small") }, 5, 5)
	top.Dirs = append(top.Dirs, small, big)
	lean.Finish(top)
	asize, count, items := top.Asize, top.Count, top.Items

	lean.Fold(top, mib)
	if len(top.Dirs) != 1 || top.Dirs[0].Name != "big" {
		t.Fatalf("dirs kept %v", top.Dirs)
	}
	if top.Small != (lean.Lump{Asize: 311, Dsize: 311, Count: 4}) {
		t.Errorf("top lump %+v", top.Small)
	}
	if len(big.Dirs) != 0 || big.Small.Count != 1 {
		t.Errorf("big keeps %v, lump %+v", big.Dirs, big.Small)
	}
	if top.Asize != asize || top.Count != count || top.Items != items {
		t.Error("folding changed the totals")
	}
	// top, its lump, big, big's lump and big.iso
	if n := lean.Entries(top); n != 5 {
		t.Errorf("entries %d, want 5", n)
	}

	lean.Fold(top, 0)
	if len(top.Dirs) != 1 {
		t.Error("Fold 0 folded")
	}
}

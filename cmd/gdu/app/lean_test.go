package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dundee/gdu/v6/internal/testdev"
	"github.com/dundee/gdu/v6/pkg/analyze"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leanTestDir makes a directory with one big file, two small ones and a
// directory to be ignored, and returns its path.
func leanTestDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, size := range map[string]int64{
		"big.bin":          2 << 20,
		"a.txt":            10,
		"sub/b.txt":        20,
		"ignored/huge.bin": 3 << 20,
	} {
		path := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(size))
		require.NoError(t, f.Close())
	}
	return root
}

func TestLeanExportWalks(t *testing.T) {
	// --mft auto falls back to the walk here, unless the test runs with
	// administrator rights, when the file table may not yet hold the files
	// just written; so only --mft off is checked in full
	for _, mode := range []string{mftAuto, mftOff} {
		root := leanTestDir(t)
		outFile := filepath.Join(t.TempDir(), "lean.json")

		_, err := runApp(&Flags{
			LogFile: "/dev/null", OutputFile: outFile, Lean: true, Mft: mode,
			IgnoreDirs: []string{filepath.Join(root, "ignored")},
		}, []string{root}, false, testdev.DevicesInfoGetterMock{})
		require.NoError(t, err, "mode %q", mode)

		content, err := os.ReadFile(outFile)
		require.NoError(t, err)
		var report []any
		require.NoError(t, json.Unmarshal(content, &report))
		meta := report[2].(map[string]any)
		if mode != mftOff {
			assert.Contains(t, []any{"walk", "mft"}, meta["ianitor_source"])
			continue
		}
		assert.Equal(t, "walk", meta["ianitor_source"])

		top := report[3].([]any)
		header := top[0].(map[string]any)
		assert.Equal(t, float64(3), header["count"], "mode %q", mode)
		lump := top[1].(map[string]any)
		assert.Equal(t, true, lump["ianitor_lump"])
		assert.Equal(t, float64(1), lump["count"], "a.txt; b.txt is in sub")

		dir, err := analyze.ReadAnalysis(bytes.NewReader(content))
		require.NoError(t, err)
		assert.Equal(t, int64(2<<20+30), dir.GetSize(), "mode %q", mode)
	}
}

func TestLeanFlagsAreChecked(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(t.TempDir(), "x.json")
	for name, flags := range map[string]*Flags{
		"no output file":   {Lean: true},
		"bad mft value":    {Lean: true, OutputFile: out, Mft: "maybe"},
		"mft on, not lean": {Mft: mftOn, OutputFile: out},
		"bad size":         {Lean: true, OutputFile: out, MinFileSize: "lots"},
		"with --top":       {Lean: true, OutputFile: out, Top: 5},
		"with --type":      {Lean: true, OutputFile: out, TypeFilter: []string{"txt"}},
	} {
		flags.LogFile = "/dev/null"
		_, err := runApp(flags, []string{root}, false, testdev.DevicesInfoGetterMock{})
		assert.Error(t, err, name)
	}
	_, err := runApp(&Flags{LogFile: "/dev/null", Lean: true, OutputFile: out},
		[]string{root, t.TempDir()}, false, testdev.DevicesInfoGetterMock{})
	assert.Error(t, err, "two paths")
}

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
		// a.txt, and b.txt as the folder sub is below --min-dir-size
		assert.Equal(t, float64(2), lump["count"])
		assert.Len(t, top, 3, "header, lump and big.bin; sub folded")
		types := meta["ianitor_types"].(map[string]any)
		assert.Equal(t, []any{float64(2 << 20), float64(1)}, types[".bin"])
		assert.Equal(t, float64(2), types[".txt"].([]any)[1])

		dir, err := analyze.ReadAnalysis(bytes.NewReader(content))
		require.NoError(t, err)
		assert.Equal(t, int64(2<<20+30), dir.GetSize(), "mode %q", mode)
	}
}

func TestIanitorIsTheLeanExport(t *testing.T) {
	root := leanTestDir(t)
	outFile := filepath.Join(t.TempDir(), "ianitor.json")
	// the Ianitor GUI passes -n and -p as well, so they must stay accepted
	output, err := runApp(&Flags{
		LogFile: "/dev/null", OutputFile: outFile, Ianitor: true, Mft: mftOff,
		IgnoreDirs: []string{filepath.Join(root, "ignored")}, MinDirSize: "0",
		NonInteractive: true, NoProgress: true,
	}, []string{root}, false, testdev.DevicesInfoGetterMock{})
	require.NoError(t, err)
	assert.Empty(t, output, "-p leaves the progress lines out")
	content, err := os.ReadFile(outFile)
	require.NoError(t, err)
	var report []any
	require.NoError(t, json.Unmarshal(content, &report))
	meta := report[2].(map[string]any)
	assert.Contains(t, meta, "ianitor_types")
	top := report[3].([]any)
	// --min-dir-size 0 keeps the folder sub
	assert.Len(t, top, 4, "header, lump, big.bin and sub")
}

func TestIanitorSaysHowMuchItHasCounted(t *testing.T) {
	root := leanTestDir(t)
	outFile := filepath.Join(t.TempDir(), "ianitor.json")
	output, err := runApp(&Flags{
		LogFile: "/dev/null", OutputFile: outFile, Ianitor: true, Mft: mftOff,
		IgnoreDirs: []string{filepath.Join(root, "ignored")}, NonInteractive: true,
	}, []string{root}, false, testdev.DevicesInfoGetterMock{})
	require.NoError(t, err)

	lines := strings.Split(output, "\n")
	var last map[string]int64
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &last))
	content, err := os.ReadFile(outFile)
	require.NoError(t, err)
	var report []any
	require.NoError(t, json.Unmarshal(content, &report))
	header := report[3].([]any)[0].(map[string]any)
	assert.Equal(t, header["gdu_dsize"], float64(last["counted"]), "the last line is the whole")
}

func TestLeanFlagsAreChecked(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(t.TempDir(), "x.json")
	for name, flags := range map[string]*Flags{
		"no output file":   {Lean: true},
		"bad mft value":    {Lean: true, OutputFile: out, Mft: "maybe"},
		"mft on, not lean": {Mft: mftOn, OutputFile: out},
		"bad size":         {Lean: true, OutputFile: out, MinFileSize: "lots"},
		"bad dir size":     {Lean: true, OutputFile: out, MinDirSize: "-3"},
		"ianitor, no file": {Ianitor: true},
		"ianitor, --depth": {Ianitor: true, OutputFile: out, Depth: 2},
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

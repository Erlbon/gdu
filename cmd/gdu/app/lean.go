package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dundee/gdu/v6/build"
	"github.com/dundee/gdu/v6/internal/common"
	"github.com/dundee/gdu/v6/internal/config"
	"github.com/dundee/gdu/v6/internal/lean"
	"github.com/dundee/gdu/v6/internal/mft"
)

// The values of --mft.
const (
	mftAuto = "auto"
	mftOn   = "on"
	mftOff  = "off"
)

// leanTypes is how many extensions the meta of a lean export names; the
// rest are added up under "*".
const leanTypes = 50

// leanConflicts are the flags a lean export does not honour; it refuses them
// rather than leaving them out silently.
var leanConflicts = []struct {
	flag string
	set  func(f *Flags) bool
}{
	{"--top", func(f *Flags) bool { return f.Top > 0 }},
	{"--depth", func(f *Flags) bool { return f.Depth > 0 }},
	{"--summarize", func(f *Flags) bool { return f.Summarize }},
	{"--output-attrs", func(f *Flags) bool { return f.OutputAttrs != "" }},
	{"--db", func(f *Flags) bool { return f.DbPath != "" }},
	{"--read-from-storage", func(f *Flags) bool { return f.ReadFromStorage }},
	{"--type", func(f *Flags) bool { return len(f.TypeFilter) > 0 }},
	{"--exclude-type", func(f *Flags) bool { return len(f.ExcludeTypeFilter) > 0 }},
	{"--min-size", func(f *Flags) bool { return f.MinSize > 0 }},
	{"--since", func(f *Flags) bool { return f.Since != "" }},
	{"--until", func(f *Flags) bool { return f.Until != "" }},
	{"--max-age", func(f *Flags) bool { return f.MaxAge != "" }},
	{"--min-age", func(f *Flags) bool { return f.MinAge != "" }},
	{"--follow-symlinks", func(f *Flags) bool { return f.FollowSymlinks }},
	{"--show-annexed-size", func(f *Flags) bool { return f.ShowAnnexedSize }},
	{"--exclusive-size", func(f *Flags) bool { return f.ExclusiveSize }},
	{"--archive-browsing", func(f *Flags) bool { return f.ArchiveBrowsing }},
}

// leanMode reports whether the run exports a lean tree: --lean, or
// --ianitor, the same with the settings Ianitor's disk space GUI relies on.
func (f *Flags) leanMode() bool {
	return f.Lean || f.Ianitor
}

// leanFlag names the flag that asked for the lean export, for messages.
func (f *Flags) leanFlag() string {
	if f.Ianitor {
		return "--ianitor"
	}
	return "--lean"
}

// checkLean validates --lean, --ianitor, --mft, --min-file-size and
// --min-dir-size.
func (a *App) checkLean(paths []string) error {
	f := a.Flags
	switch f.Mft {
	case "", mftAuto, mftOn, mftOff:
	default:
		return fmt.Errorf("--mft must be auto, on or off, not %q", f.Mft)
	}
	if !f.leanMode() {
		if f.Mft == mftOn {
			return errors.New("--mft on needs --lean")
		}
		return nil
	}
	if f.OutputFile == "" {
		return fmt.Errorf("%s needs --output-file", f.leanFlag())
	}
	if len(paths) != 1 {
		return fmt.Errorf("%s scans exactly one directory", f.leanFlag())
	}
	if _, err := a.leanOptions(); err != nil {
		return err
	}
	for _, c := range leanConflicts {
		if c.set(f) {
			return fmt.Errorf("%s and %s cannot be used at once", f.leanFlag(), c.flag)
		}
	}
	return nil
}

// leanSettings are the thresholds of a lean export.
type leanSettings struct {
	files      lean.Options
	minDirSize int64
}

func (a *App) leanOptions() (leanSettings, error) {
	files, err := parseLeanSize("--min-file-size", a.Flags.MinFileSize)
	if err != nil {
		return leanSettings{}, err
	}
	dirs, err := parseLeanSize("--min-dir-size", a.Flags.MinDirSize)
	if err != nil {
		return leanSettings{}, err
	}
	return leanSettings{files: lean.Options{MinFileSize: files}, minDirSize: dirs}, nil
}

// parseLeanSize reads the size of flag; empty is lean.DefaultMinFileSize.
func parseLeanSize(flag, value string) (int64, error) {
	if value == "" {
		return lean.DefaultMinFileSize, nil
	}
	size, err := lean.ParseSize(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", flag, err)
	}
	return size, nil
}

// runLean scans the one path into a lean tree and writes it to the output
// file as JSON.
func (a *App) runLean(paths []string, s *config.Settings) error {
	path := build.RootPathPrefix + paths[0]
	if _, err := a.PathChecker(path); err != nil {
		return err
	}
	opts, err := a.leanOptions()
	if err != nil {
		return err
	}
	var output io.Writer = os.Stdout
	var file *outputFile
	if a.Flags.OutputFile != "-" {
		if file, err = newOutputFile(a.Flags.OutputFile); err != nil {
			return err
		}
		output = file
	}

	started := time.Now()
	var counted atomic.Int64
	stopProgress := func() {}
	if a.Flags.Ianitor && !a.Flags.NoProgress && file != nil {
		stopProgress = writeLeanProgress(a.Writer, &counted)
	}
	root, types, source, err := scanLean(path, a.Flags.Mft, opts.files, s, &counted)
	stopProgress()
	if err != nil {
		return fmt.Errorf("scanning dir: %w", err)
	}
	lean.Finish(root)
	lean.Fold(root, opts.minDirSize)
	slog.Info("lean scan done", "source", source, "took", time.Since(started),
		"files", root.Count, "entries", lean.Entries(root))

	err = lean.WriteJSON(output, root, path, lean.Header{
		Progver: build.Version, Timestamp: time.Now().Unix(), Source: source,
		Types: types.Top(leanTypes),
	})
	if file != nil {
		err = errors.Join(err, file.Close())
	}
	return err
}

// writeLeanProgress writes the disk usage counted so far to w as a JSON line,
// twice a second and once more when the returned function stops it. Nothing is
// written while nothing is counted, as when the file table is read.
func writeLeanProgress(w io.Writer, counted *atomic.Int64) (stop func()) {
	write := func() {
		if n := counted.Load(); n > 0 {
			fmt.Fprintf(w, "{\"counted\":%d}\n", n)
		}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				write()
			case <-done:
				write()
				return
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}

// scanLean scans path with the file table where mode allows and it can be
// read, and otherwise with the folder walk, which adds up what it has counted
// so far in counted. It returns the tree, the files counted by extension, and
// which of the two scans it used.
func scanLean(
	path, mode string, opts lean.Options, s *config.Settings, counted *atomic.Int64,
) (*lean.Dir, *lean.Types, string, error) {
	if mode != mftOff {
		root, types, err := scanMft(path, opts, s)
		if err == nil {
			return root, types, "mft", nil
		}
		if mode == mftOn {
			return nil, nil, "", err
		}
		slog.Info("file table not read, walking the folders", "reason", err)
	}
	ignore := common.NewUI(nil, s).CreateIgnoreFunc()
	types := lean.NewTypes()
	root, err := lean.Walk(path, opts, lean.IgnoreDir(ignore), types, counted)
	return root, types, "walk", err
}

// scanMft reads the file table of the volume holding path and returns the
// tree below path, without the directories the settings leave out, and its
// files counted by extension.
func scanMft(path string, opts lean.Options, s *config.Settings) (*lean.Dir, *lean.Types, error) {
	vol, err := mft.OpenVolume(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err := vol.Close(); err != nil {
			slog.Warn("closing the volume", "err", err)
		}
	}()
	types := lean.NewTypes()
	tree, err := mft.Scan(vol, opts, types)
	if err != nil {
		return nil, nil, err
	}
	root := mft.Find(tree.Root, vol.Rel)
	if root == nil {
		return nil, nil, fmt.Errorf("%s is not in the file table of %s", path, vol.MountPath)
	}
	root.Name = filepath.Base(path)

	// the file table holds one volume, so there are no other filesystems
	// to leave out, and checking each directory for one would be slow
	scan := *s
	scan.Scan.IgnoreOtherFilesystems = false
	ignore := common.NewUI(nil, &scan).CreateIgnoreFunc()
	pruneIgnored(root, path, ignore)
	tree.CountTypes(root)
	return root, types, nil
}

// pruneIgnored drops the directories below d, at path, that ignore leaves
// out.
func pruneIgnored(d *lean.Dir, path string, ignore func(name, path string) bool) {
	kept := d.Dirs[:0]
	for _, sub := range d.Dirs {
		subPath := filepath.Join(path, sub.Name)
		if ignore(sub.Name, subPath) {
			continue
		}
		pruneIgnored(sub, subPath, ignore)
		kept = append(kept, sub)
	}
	clear(d.Dirs[len(kept):])
	d.Dirs = kept
}

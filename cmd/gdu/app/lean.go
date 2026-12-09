package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

// checkLean validates --lean, --mft and --min-file-size.
func (a *App) checkLean(paths []string) error {
	f := a.Flags
	switch f.Mft {
	case "", mftAuto, mftOn, mftOff:
	default:
		return fmt.Errorf("--mft must be auto, on or off, not %q", f.Mft)
	}
	if !f.Lean {
		if f.Mft == mftOn {
			return errors.New("--mft on needs --lean")
		}
		return nil
	}
	if f.OutputFile == "" {
		return errors.New("--lean needs --output-file")
	}
	if len(paths) != 1 {
		return errors.New("--lean scans exactly one directory")
	}
	if _, err := a.leanOptions(); err != nil {
		return err
	}
	for _, c := range leanConflicts {
		if c.set(f) {
			return fmt.Errorf("--lean and %s cannot be used at once", c.flag)
		}
	}
	return nil
}

func (a *App) leanOptions() (lean.Options, error) {
	if a.Flags.MinFileSize == "" {
		return lean.Options{MinFileSize: lean.DefaultMinFileSize}, nil
	}
	size, err := lean.ParseSize(a.Flags.MinFileSize)
	if err != nil {
		return lean.Options{}, fmt.Errorf("--min-file-size: %w", err)
	}
	return lean.Options{MinFileSize: size}, nil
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
	root, source, err := scanLean(path, a.Flags.Mft, opts, s)
	if err != nil {
		return fmt.Errorf("scanning dir: %w", err)
	}
	lean.Finish(root)
	slog.Info("lean scan done", "source", source, "took", time.Since(started), "files", root.Count)

	err = lean.WriteJSON(output, root, path, lean.Header{
		Progver: build.Version, Timestamp: time.Now().Unix(), Source: source,
	})
	if file != nil {
		err = errors.Join(err, file.Close())
	}
	return err
}

// scanLean scans path with the file table where mode allows and it can be
// read, and otherwise with the folder walk. It returns the tree and which
// of the two it used.
func scanLean(path, mode string, opts lean.Options, s *config.Settings) (*lean.Dir, string, error) {
	if mode != mftOff {
		root, err := scanMft(path, opts, s)
		if err == nil {
			return root, "mft", nil
		}
		if mode == mftOn {
			return nil, "", err
		}
		slog.Info("file table not read, walking the folders", "reason", err)
	}
	ignore := common.NewUI(nil, s).CreateIgnoreFunc()
	root, err := lean.Walk(path, opts, lean.IgnoreDir(ignore))
	return root, "walk", err
}

// scanMft reads the file table of the volume holding path and returns the
// tree below path, without the directories the settings leave out.
func scanMft(path string, opts lean.Options, s *config.Settings) (*lean.Dir, error) {
	vol, err := mft.OpenVolume(path)
	if err != nil {
		return nil, err
	}
	tree, err := mft.Scan(vol, opts)
	if closeErr := vol.Close(); err == nil && closeErr != nil {
		slog.Warn("closing the volume", "err", closeErr)
	}
	if err != nil {
		return nil, err
	}
	root := mft.Find(tree.Root, vol.Rel)
	if root == nil {
		return nil, fmt.Errorf("%s is not in the file table of %s", path, vol.MountPath)
	}
	root.Name = filepath.Base(path)

	// the file table holds one volume, so there are no other filesystems
	// to leave out, and checking each directory for one would be slow
	scan := *s
	scan.Scan.IgnoreOtherFilesystems = false
	ignore := common.NewUI(nil, &scan).CreateIgnoreFunc()
	pruneIgnored(root, path, ignore)
	return root, nil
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

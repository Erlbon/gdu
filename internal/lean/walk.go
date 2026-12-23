package lean

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
)

// IgnoreDir reports whether the directory name at path is left out of a walk.
type IgnoreDir func(name, path string) bool

// Walk scans the directory at root with the ordinary folder walk, several
// directories at once, and returns its lean tree, not yet finished (see
// Finish). Every file is also counted by extension into types, when it is
// not nil, and the disk usage is added to counted while the walk runs, so
// that it can be said how far it is. Symbolic links and junctions are counted
// as the links they are, never followed. A directory that cannot be read is
// kept with ReadError set; only when root itself cannot be read does Walk fail.
func Walk(root string, opts Options, ignore IgnoreDir, types *Types, counted *atomic.Int64) (*Dir, error) {
	entries, err := os.ReadDir(root)
	if err != nil && len(entries) == 0 {
		return nil, err
	}
	limit := 4 * runtime.GOMAXPROCS(0)
	w := &walker{
		opts:     opts,
		ignore:   ignore,
		sem:      make(chan struct{}, limit),
		links:    newLinkSet(),
		counted:  counted,
		counting: types != nil,
		free:     make(chan *Types, limit+1),
	}
	top := &Dir{Name: filepath.Base(root), ReadError: err != nil}
	first := w.counter()
	w.fill(top, root, entries, first)
	w.wg.Wait()
	if types != nil {
		for _, t := range w.counters {
			types.Merge(t)
		}
	}
	return top, nil
}

type walker struct {
	opts    Options
	ignore  IgnoreDir
	sem     chan struct{}
	wg      sync.WaitGroup
	links   *linkSet
	counted *atomic.Int64

	// the type counts: one per goroutine walking at a time, handed from
	// goroutine to goroutine through free, and merged when all are done
	counting bool
	free     chan *Types
	mu       sync.Mutex
	counters []*Types
}

// counter returns a type count no other goroutine is using, nil when the
// walk counts no types.
func (w *walker) counter() *Types {
	if !w.counting {
		return nil
	}
	select {
	case t := <-w.free:
		return t
	default:
	}
	t := NewTypes()
	w.mu.Lock()
	w.counters = append(w.counters, t)
	w.mu.Unlock()
	return t
}

// walk reads the directory at path into d.
func (w *walker) walk(d *Dir, path string, types *Types) {
	entries, err := os.ReadDir(path)
	if err != nil {
		d.ReadError = true
	}
	w.fill(d, path, entries, types)
}

// fill counts entries, the entries of d at path, and walks its directories:
// in a goroutine of their own while fewer than the limit run, otherwise
// here.
func (w *walker) fill(d *Dir, path string, entries []os.DirEntry, types *Types) {
	var subdirs []string
	var usage int64
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(path, name)
		if e.IsDir() {
			if w.ignore != nil && w.ignore(name, full) {
				continue
			}
			d.Dirs = append(d.Dirs, &Dir{Name: name})
			subdirs = append(subdirs, full)
			continue
		}
		info, err := e.Info()
		if err != nil {
			// gone since the directory was read
			continue
		}
		asize, dsize, counted := fileSizes(info, full, w.links)
		if !counted {
			continue
		}
		d.Add(w.opts, e.Name, asize, dsize)
		usage += dsize
		if types != nil {
			types.AddName(name, dsize)
		}
	}
	w.counted.Add(usage)
	for i, sub := range d.Dirs {
		select {
		case w.sem <- struct{}{}:
			w.wg.Go(func() {
				t := w.counter()
				w.walk(sub, subdirs[i], t)
				if t != nil {
					w.free <- t
				}
				<-w.sem
			})
		default:
			w.walk(sub, subdirs[i], types)
		}
	}
}

// linkSet remembers the files with more than one hard link already counted,
// so each is counted once.
type linkSet struct {
	mu   sync.Mutex
	seen map[[2]uint64]struct{}
}

func newLinkSet() *linkSet {
	return &linkSet{seen: map[[2]uint64]struct{}{}}
}

// first reports whether the file key is seen for the first time.
func (s *linkSet) first(key [2]uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[key]; ok {
		return false
	}
	s.seen[key] = struct{}{}
	return true
}

// Package treewalk finds files in a directory tree without waiting on a
// directory that doesn't answer.
//
// macOS blocks listing a folder it guards, such as ~/Desktop or ~/Documents,
// until the user answers a permission dialog, however long that takes. The
// dialog can be behind other windows, or the user away. A walk from the home
// directory reaches those folders, so Find moves on from a directory whose
// listing stalls, as do later walks until that listing returns.
package treewalk

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// stallAfter is how long Find waits on a directory listing while other
// directories wait on it.
const stallAfter = 250 * time.Millisecond

// readDir is os.ReadDir; tests make it stall.
var readDir = os.ReadDir

// A listing is a directory listing under way. Walks that reach the
// directory meanwhile wait on it rather than list it again, so a stalled
// directory holds up one thread, however many walks reach it.
type listing struct {
	start   time.Time
	done    chan struct{} // closed once entries is set
	entries []fs.DirEntry
}

var (
	listingsMu sync.Mutex
	listings   = map[string]*listing{}
)

// join returns the listing of dir under way, starting one if there is none.
func join(dir string) (l *listing, started bool) {
	listingsMu.Lock()
	defer listingsMu.Unlock()
	if l := listings[dir]; l != nil {
		return l, false
	}
	l = &listing{start: time.Now(), done: make(chan struct{})}
	listings[dir] = l
	return l, true
}

func (l *listing) run(dir string) {
	l.entries, _ = readDir(dir)
	listingsMu.Lock()
	delete(listings, dir)
	listingsMu.Unlock()
	close(l.done)
}

// Find returns the paths of the files under root whose names match accepts,
// skipping hidden directories, node_modules and vendor below root, in the
// order filepath.WalkDir visits them. It leaves out a directory whose
// listing takes stallAfter while others wait to be listed. When ctx is done,
// it returns what it has found.
func Find(ctx context.Context, root string, match func(name string) bool) []string {
	if ctx.Err() != nil {
		return nil
	}
	w := &walk{match: match, done: make(chan struct{}), todo: []item{{root, true}}, drop: make(chan struct{})}
	go w.work(w.drop)
	tick := time.NewTicker(stallAfter / 4)
	defer tick.Stop()
	for {
		select {
		case <-w.done:
			return w.found
		case <-ctx.Done():
			w.mu.Lock()
			defer w.mu.Unlock()
			w.stopped = true
			close(w.drop)
			// Files found but not yet reached come after any directory left out.
			for _, it := range slices.Backward(w.todo) {
				if !it.dir {
					w.found = append(w.found, it.path)
				}
			}
			return w.found
		case <-tick.C:
			w.mu.Lock()
			stalled := w.reading != "" && time.Since(w.since) >= stallAfter && w.dirsLeft()
			dir := w.reading
			if stalled {
				w.reading = ""
				close(w.drop)
				w.drop = make(chan struct{})
				go w.work(w.drop)
			}
			w.mu.Unlock()
			if stalled {
				slog.Info("treewalk: moving on without a directory whose listing stalled", "dir", dir)
			}
		}
	}
}

type item struct {
	path string
	dir  bool
}

type walk struct {
	match func(name string) bool
	done  chan struct{} // closed when the walk is complete

	mu      sync.Mutex
	todo    []item // the next last
	found   []string
	drop    chan struct{} // the current worker's; closed when Find replaces it or stops the walk
	reading string        // the directory whose listing the worker awaits, if any
	since   time.Time     // when that listing started
	stopped bool
}

// work walks until the walk is complete, or until Find stops the walk or
// replaces this worker.
func (w *walk) work(drop chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for !w.stopped {
		if len(w.todo) == 0 {
			close(w.done)
			return
		}
		it := w.todo[len(w.todo)-1]
		w.todo = w.todo[:len(w.todo)-1]
		if !it.dir {
			w.found = append(w.found, it.path)
			continue
		}
		l, started := join(it.path)
		if !started && time.Since(l.start) >= stallAfter && w.dirsLeft() {
			continue
		}
		w.reading, w.since = it.path, l.start
		w.mu.Unlock()
		if started {
			l.run(it.path)
		} else {
			select {
			case <-l.done:
			case <-drop:
			}
		}
		w.mu.Lock()
		if drop != w.drop || w.stopped {
			return
		}
		w.reading = ""
		w.todo = append(w.todo, w.children(it.path, l.entries)...)
	}
}

// dirsLeft reports whether directories other than the one being listed
// wait to be listed.
func (w *walk) dirsLeft() bool {
	return slices.ContainsFunc(w.todo, func(it item) bool { return it.dir })
}

// children returns the items to walk in dir, last first.
func (w *walk) children(dir string, entries []fs.DirEntry) []item {
	var items []item
	for _, e := range slices.Backward(entries) {
		name := e.Name()
		switch {
		case e.IsDir():
			if !strings.HasPrefix(name, ".") && name != "node_modules" && name != "vendor" {
				items = append(items, item{filepath.Join(dir, name), true})
			}
		case w.match(name):
			items = append(items, item{filepath.Join(dir, name), false})
		}
	}
	return items
}

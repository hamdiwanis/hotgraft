package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// watcher summarizes the source files of folders, to notice saves. It polls:
// that works the same on every system and file system, without a limit on
// watched folders. Listing a folder costs much more than checking a file, so
// it lists one only when the folder itself changed.
type watcher struct {
	dirs map[string]*watchedDir
	file string        // the user's -overlay file, if there is one: watched too
	cost time.Duration // how long the last look at everything took
}

type watchedDir struct {
	mtime  time.Time // the folder's modification time when it was listed
	listed time.Time
	names  []string // its source files
	stats  []os.FileInfo
	state  string
}

// snapshot returns the state of the source files in each of dirs: their
// names, sizes and modification times. Any save changes it.
func (w *watcher) snapshot(dirs []string) map[string]string {
	t0 := time.Now()
	if w.dirs == nil {
		w.dirs = map[string]*watchedDir{}
	}
	out := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		d := w.dirs[dir]
		if d == nil {
			d = &watchedDir{}
			w.dirs[dir] = d
		}
		d.look(dir)
		out[dir] = d.state
	}
	if w.file != "" {
		out[w.file] = build.Stamp([]string{w.file})
	}
	w.cost = time.Since(t0)
	return out
}

// settled is how old a folder's modification time must be for the next
// change to be sure to alter it: some file systems count in seconds.
const settled = 2 * time.Second

// upToDate reports whether a folder, of which fi was just read, still has the
// files it had when it was listed, with the modification time mtime.
func upToDate(fi os.FileInfo, mtime, listed time.Time) bool {
	// On Windows a folder's time can lag behind.
	return runtime.GOOS != "windows" && fi.ModTime().Equal(mtime) && listed.Sub(mtime) > settled
}

func (d *watchedDir) look(dir string) {
	fi, err := build.FS.Stat(dir)
	if err != nil {
		*d = watchedDir{} // deleted, or being replaced
		return
	}
	if !upToDate(fi, d.mtime, d.listed) {
		now := time.Now()
		ents, err := build.FS.ReadDir(dir)
		if err != nil {
			*d = watchedDir{}
			return
		}
		var names []string
		for _, e := range ents {
			if !e.IsDir() && watched(e.Name()) {
				names = append(names, e.Name())
			}
		}
		d.mtime, d.listed, d.names = fi.ModTime(), now, names
		d.stats = nil
	}
	same := len(d.stats) == len(d.names)
	stats := make([]os.FileInfo, len(d.names))
	for i, n := range d.names {
		// nil for a file that is gone, or a link to nowhere.
		stats[i], _ = build.FS.Stat(dir + string(filepath.Separator) + n)
		same = same && sameFile(stats[i], d.stats[i])
	}
	if same {
		return
	}
	d.stats = stats
	var sb strings.Builder
	for i, n := range d.names {
		if fi := stats[i]; fi != nil {
			fmt.Fprintf(&sb, "%s:%d:%d;", n, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	d.state = sb.String()
}

func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// watched reports whether a save of a file with this name matters.
func watched(name string) bool {
	return build.IsSource(name) || strings.HasSuffix(name, ".s") && name[0] != '_' && name[0] != '.'
}

// interval returns how long to wait before looking again: poll, or longer in
// a program so large that looking would keep a core more than 5% busy. A look
// also takes long if the computer stops during it, to suspend for example: that
// is no reason to miss saves for minutes.
func (w *watcher) interval(poll time.Duration) time.Duration {
	return max(poll, min(20*w.cost, 2*time.Second))
}

// spare returns how much longer a look may take: until it would make the
// interval longer (a little less, since waking up costs time too), or in a
// program where it does already, a fraction more.
func (w *watcher) spare(poll time.Duration) time.Duration {
	return max(poll/25-w.cost, w.cost/4)
}

// savedSince reports whether a source file in dir was saved at t or later.
func savedSince(dir string, t time.Time) bool {
	ents, _ := build.FS.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() || !watched(e.Name()) {
			continue
		}
		if fi, err := build.FS.Stat(filepath.Join(dir, e.Name())); err == nil && !fi.ModTime().Before(t) {
			return true
		}
	}
	return false
}

package main

import (
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// embeds watches the files that the program's packages embed (//go:embed).
// Their contents are part of the program, which has usually parsed them by
// now: only a restart shows a change, unless the program or the user says
// otherwise (liveembed.go).
//
// There can be thousands, and a patch should not have to wait until hgo has
// looked at all of them. So each look checks only as many as there is time
// for (watcher.spare), and the next one goes on from there.
type embeds struct {
	pkgs  map[string]*embedPkg // by package folder; only those that embed something
	all   []embedPath          // what is in pkgs, for look; nil if that changed
	next  int                  // where look goes on in all
	dirty bool                 // a look found a change
	since time.Time            // when it did
	moved bool                 // files came or went, not only changed
	why   []string             // how the files differ from the program's: reasons to restart
	files []embedName          // those files

	// of has the folder of the package that is tested for that of the external
	// test package of hgo test, which is made up.
	of map[string]string
}

// embedName is a file that the package in dir embeds.
type embedName struct{ dir, file string }

// embedPkg is a package that embeds files.
type embedPkg struct {
	program  build.Embeds             // what the running program was built with
	files    map[string]bool          // its files, without leftovers
	patterns []string                 // what to watch: ahead of program if the code on disk does not build
	seen     covered                  // the files as of the last look, or before the build
	built    map[string]stamp         // files when they had the contents in the program; missing if unknown
	sums     func() map[string]uint64 // of those contents
	summed   map[string]stamp         // what built was for sums
	left     map[string]bool          // files the patterns cover, but go build leaves out
	relist   bool                     // files came or went: go list knows whether they count
	wrote    bool                     // the program changed some while it started: what it has is not known
}

// covered is where a package's patterns lead: the files, and the folders
// where a file could be added. Names have slashes and are relative to the
// package's folder. It has files that go build leaves out, such as those of
// a module in a subfolder; which ones are embedded is for go list to say.
type covered struct {
	files map[string]stamp
	dirs  map[string]*embedDir
}

// stamp tells the versions of a file apart. It is zero without a file.
type stamp struct {
	there       bool
	size, mtime int64
}

func stampOf(file string) stamp {
	fi, err := build.FS.Stat(file)
	if err != nil {
		return stamp{}
	}
	return stamp{true, fi.Size(), fi.ModTime().UnixNano()}
}

// embedDir is a folder in which a new name can matter.
type embedDir struct {
	globs  []string // names a pattern asks for
	tree   bool     // embedded with everything in it...
	hidden bool     // ...also names that begin with "." or "_" ("all:")
	mtime  time.Time
	listed time.Time
	ents   []os.DirEntry
}

// embedPath is a file, or a folder if dir is set.
type embedPath struct {
	path  string
	stamp stamp
	dir   *embedDir
}

// cover finds what patterns lead to in the package's folder pkg.
func cover(pkg string, patterns []string) covered {
	c := covered{map[string]stamp{}, map[string]*embedDir{}}
	file := func(p string) string { return filepath.Join(pkg, filepath.FromSlash(p)) }
	// list lists a folder before the files in it are looked at: one that is
	// added in between is noticed by the next look.
	list := func(p string) *embedDir {
		d := c.dirs[p]
		if d == nil {
			d = &embedDir{}
			d.read(file(p))
			c.dirs[p] = d
		}
		return d
	}
	var tree func(p string, hidden bool)
	tree = func(p string, hidden bool) {
		d := list(p)
		d.tree, d.hidden = true, d.hidden || hidden
		for _, e := range d.ents {
			sub := path.Join(p, e.Name())
			switch {
			case !inTree(e.Name(), hidden):
			case e.IsDir():
				tree(sub, hidden)
			case e.Type().IsRegular(): // links are left out
				c.files[sub] = stampOf(file(sub))
			}
		}
	}
	var match func(p string, elems []string, hidden bool)
	match = func(p string, elems []string, hidden bool) {
		if len(elems) == 0 {
			if fi, err := build.FS.Lstat(file(p)); err == nil && fi.IsDir() {
				tree(p, hidden)
			} else {
				c.files[p] = stampOf(file(p))
			}
			return
		}
		if !strings.ContainsAny(elems[0], `*?[\`) {
			p = path.Join(p, elems[0])
			if !stampOf(file(p)).there {
				c.files[p] = stamp{} // to notice when it is made
				return
			}
			match(p, elems[1:], hidden)
			return
		}
		d := list(p)
		d.globs = append(d.globs, elems[0])
		for _, e := range d.ents {
			if len(elems) > 1 && !e.IsDir() {
				continue
			}
			if ok, _ := path.Match(elems[0], e.Name()); ok && !build.Leftover(e.Name()) {
				match(path.Join(p, e.Name()), elems[1:], hidden)
			}
		}
	}
	for _, pat := range patterns {
		pat, hidden := strings.CutPrefix(pat, "all:")
		if fs.ValidPath(pat) && pat != "." { // others are for go build to report
			match(".", strings.Split(pat, "/"), hidden)
		}
	}
	return c
}

// inTree reports whether a name in an embedded folder is embedded too.
func inTree(name string, hidden bool) bool {
	return (hidden || name[0] != '.' && name[0] != '_') && !build.Leftover(name)
}

func (d *embedDir) read(dir string) {
	d.listed = time.Now()
	d.mtime, d.ents = time.Time{}, nil
	if fi, err := build.FS.Stat(dir); err == nil {
		d.mtime = fi.ModTime()
		d.ents, _ = build.FS.ReadDir(dir)
	}
}

// names returns the names in the folder that matter.
func (d *embedDir) names() []string {
	var out []string
	for _, e := range d.ents {
		n := e.Name()
		if d.tree && inTree(n, d.hidden) || !build.Leftover(n) && slices.ContainsFunc(d.globs, func(g string) bool {
			ok, _ := path.Match(g, n)
			return ok
		}) {
			out = append(out, n)
		}
	}
	return out
}

// same reports whether the folder has the names it had. Like the watcher, it
// lists the folder only if its modification time is not to be trusted.
func (d *embedDir) same(dir string) bool {
	fi, err := build.FS.Stat(dir)
	if err != nil {
		return false
	}
	if upToDate(fi, d.mtime, d.listed) {
		return true
	}
	now := *d
	now.read(dir)
	if !slices.Equal(now.names(), d.names()) {
		return false
	}
	*d = now
	return true
}

// embedded returns the files that go list reports without the leftovers of
// editors that are not in c.
func (c covered) embedded(files []string) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		if _, ok := c.files[f]; ok || !slices.ContainsFunc(strings.Split(f, "/"), build.Leftover) {
			out[f] = true
		}
	}
	return out
}

// equal reports whether c and o have the same files.
func (c covered) equal(o covered) bool { return maps.Equal(c.files, o.files) }

// more reports whether c has a file that o has not.
func (c covered) more(o covered) bool {
	for f, st := range c.files {
		if st.there && !o.files[f].there {
			return true
		}
	}
	return false
}

// savedSince reports whether a file was saved at t or later, or could have
// come or gone since.
func (c covered) savedSince(t time.Time) bool {
	for _, st := range c.files {
		if st.there && st.mtime >= t.UnixNano() {
			return true
		}
	}
	for _, d := range c.dirs {
		if !d.mtime.Before(t) {
			return true
		}
	}
	return false
}

// add starts to watch what the package in dir embeds. The build or the patch
// that put it in the program began at t0.
func (e *embeds) add(dir string, emb build.Embeds, t0 time.Time) *embedPkg {
	p := &embedPkg{program: emb, patterns: emb.Patterns, seen: cover(dir, emb.Patterns), built: map[string]stamp{}, left: map[string]bool{}}
	p.files = p.seen.embedded(emb.Files)
	if e.pkgs == nil {
		e.pkgs = map[string]*embedPkg{}
	}
	e.pkgs[dir], e.all = p, nil
	for f := range p.files {
		if st := p.seen.files[f]; st.mtime < t0.UnixNano() {
			p.built[f] = st
		}
	}
	for f := range p.seen.files {
		p.left[f] = !p.files[f]
	}
	if p.seen.savedSince(t0) {
		p.seen = covered{} // not what is there now
		e.found()
	}
	return p
}

// begin records the files as they are before a build.
func (e *embeds) begin() {
	for dir, p := range e.pkgs {
		p.seen = cover(dir, p.patterns)
	}
	e.all, e.why, e.files, e.dirty, e.moved = nil, nil, nil, false, false
}

// builtFrom makes what the packages in dirs embed the files to watch, after
// a build that began at t0.
func (e *embeds) builtFrom(b *build.Builder, dirs []string, t0 time.Time) {
	before := e.pkgs
	e.pkgs, e.all = nil, nil
	for _, dir := range dirs {
		emb := b.Embeds(dir)
		if len(emb.Patterns) == 0 {
			continue
		}
		p := e.add(dir, emb, t0)
		if was := before[dir]; was != nil && slices.Equal(was.patterns, emb.Patterns) {
			p.seen = was.seen // before the build
			for f := range p.files {
				p.built[f] = p.seen.files[f]
			}
		}
	}
	e.dirty = false // saved tells
}

// remember is called when the program was built from the files as they were
// last seen.
func (e *embeds) remember() {
	for dir, p := range e.pkgs {
		p.remember(dir)
	}
}

// expect watches what packages will embed once their code builds: a file a
// pattern asks for may be missing still. t0 is when hgo tried.
func (e *embeds) expect(patterns map[string][]string, t0 time.Time) {
	for dir, pats := range patterns {
		p := e.pkgs[dir]
		switch {
		case p == nil && len(pats) == 0, p != nil && slices.Equal(p.patterns, pats):
			continue
		case p == nil:
			if e.pkgs == nil {
				e.pkgs = map[string]*embedPkg{}
			}
			p = &embedPkg{}
			e.pkgs[dir] = p
		}
		p.patterns, p.seen, e.all = pats, cover(dir, pats), nil
		if p.seen.savedSince(t0) {
			p.seen = covered{}
			e.found()
		}
	}
}

// remember sums up the contents that the program has, in the background, to
// tell later whether a save changed them.
func (p *embedPkg) remember(dir string) {
	sums := make(chan map[string]uint64, 1)
	files, known, before := maps.Clone(p.built), p.summed, p.sums
	p.summed = files
	go func() {
		out, was := map[string]uint64{}, map[string]uint64{}
		if before != nil {
			was = before()
		}
		for f, st := range files {
			if sum, ok := was[f]; ok && known[f] == st {
				out[f] = sum
				continue
			}
			file := filepath.Join(dir, filepath.FromSlash(f))
			if sum, err := contents(file); err == nil && stampOf(file) == st {
				out[f] = sum
			}
		}
		sums <- out
	}()
	p.sums = sync.OnceValue(func() map[string]uint64 { return <-sums })
}

var sumSeed = maphash.MakeSeed()

// contents returns a hash of a file's contents.
func contents(file string) (uint64, error) {
	f, err := build.Open(build.FS.Actual(file))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var h maphash.Hash
	h.SetSeed(sumSeed)
	if _, err := io.Copy(&h, f); err != nil {
		return 0, err
	}
	return h.Sum64(), nil
}

// look checks some of the files, at least one, until the given time, and
// reports whether it or an earlier look found a change.
func (e *embeds) look(until time.Time) bool {
	if e.dirty {
		return true
	}
	if e.all == nil {
		for dir, p := range e.pkgs {
			for f, st := range p.seen.files {
				e.all = append(e.all, embedPath{path: filepath.Join(dir, filepath.FromSlash(f)), stamp: st})
			}
			for f, d := range p.seen.dirs {
				e.all = append(e.all, embedPath{path: filepath.Join(dir, filepath.FromSlash(f)), dir: d})
			}
		}
	}
	for range e.all {
		e.next = (e.next + 1) % len(e.all)
		w := e.all[e.next]
		if w.dir != nil && !w.dir.same(w.path) || w.dir == nil && stampOf(w.path) != w.stamp {
			e.found()
			return true
		}
		if !time.Now().Before(until) {
			break
		}
	}
	return false
}

// found makes the next refresh and compare find out what a change is about.
func (e *embeds) found() { e.dirty, e.since = true, time.Now() }

// refresh reports whether files are still changing, after a look that found a
// change. It gives up after a while: a program can write to a file that it
// embeds all the time.
func (e *embeds) refresh() bool { return e.scan() && time.Since(e.since) < 3*time.Second }

// scan looks at all files and reports whether they changed since the last scan.
func (e *embeds) scan() bool {
	changed := false
	for dir, p := range e.pkgs {
		now := cover(dir, p.patterns)
		if now.equal(p.seen) {
			p.seen = now
			continue
		}
		changed, e.moved = true, e.moved || now.more(p.seen) || p.seen.more(now)
		p.seen = now
	}
	e.all = nil
	return changed
}

// saved reports whether a file changed since the build began.
func (e *embeds) saved() bool {
	for dir, p := range e.pkgs {
		if !cover(dir, p.patterns).equal(p.seen) {
			return true
		}
	}
	return false
}

// started is called when the program has started. What changed in the files
// meanwhile is most likely its own doing, and would be again the next time: it
// is not a save. started returns the files that are not known to be the same as
// in the program.
func (e *embeds) started() []string {
	e.scan()
	var differ []string
	for dir, p := range e.pkgs {
		before := len(differ)
		for f := range p.files {
			if !p.seen.files[f].there {
				delete(p.files, f)
				differ = append(differ, e.shown(dir, f))
			}
		}
		for f, st := range p.seen.files {
			switch {
			case p.files[f] && st != p.built[f]:
				p.built[f] = st
				was, ok := p.sums()[f]
				if now, err := contents(filepath.Join(dir, filepath.FromSlash(f))); !ok || err != nil || now != was {
					differ = append(differ, e.shown(dir, f))
				}
			case st.there && !p.files[f] && !p.left[f]:
				p.files[f], p.built[f] = true, st
				differ = append(differ, e.shown(dir, f))
			}
		}
		p.wrote = len(differ) > before
	}
	e.why, e.files, e.dirty, e.moved = nil, nil, false, false
	return sortedOnce(differ)
}

// settle is how long files have to stay the same before a save is over: poll,
// or longer if one came or went. Many programs save by writing a temporary
// file beside the old one, or delete the old one first.
func (e *embeds) settle(poll time.Duration) time.Duration {
	if e.moved {
		return max(poll, 100*time.Millisecond)
	}
	return poll
}

// compare works out how the files that scan saw differ from those in the
// program. It returns the packages whose files came or went, and whether a
// file was saved without a change.
func (e *embeds) compare() (relist []string, same bool) {
	if !e.dirty {
		return nil, false
	}
	e.why, e.files, e.dirty, e.moved = nil, nil, false, false
	for dir, p := range e.pkgs {
		p.relist = false
		for f := range p.files {
			switch st := p.seen.files[f]; {
			case !st.there:
				p.relist = true
			case st != p.built[f]:
				was, ok := p.sums()[f]
				if now, err := contents(filepath.Join(dir, filepath.FromSlash(f))); !ok || err != nil || now != was {
					e.differs("changed", dir, f)
					continue
				}
				p.built[f], same = st, true
			}
		}
		for f, st := range p.seen.files {
			p.relist = p.relist || st.there && !p.files[f] && !p.left[f]
		}
		if p.relist {
			relist = append(relist, dir)
		}
	}
	return relist, same
}

// resolve finds out from what go list said last whether the files that came
// or went are embedded. If the patterns are new, whether the variables
// changed is for the diff to say.
func (e *embeds) resolve(b *build.Builder) {
	for dir, p := range e.pkgs {
		if !p.relist {
			continue
		}
		p.relist = false
		now := b.Embeds(dir)
		if !slices.Equal(now.Patterns, p.program.Patterns) {
			continue
		}
		files := p.seen.embedded(now.Files)
		for f := range files {
			if !p.files[f] {
				e.differs("added", dir, f)
			}
		}
		for f := range p.files {
			if !files[f] {
				e.differs("removed", dir, f)
			}
		}
		for f := range p.seen.files {
			p.left[f] = !files[f]
		}
	}
}

// patched updates the files to watch after a patch that began at t0 and
// compiled the package in dir.
func (e *embeds) patched(dir string, emb build.Embeds, t0 time.Time) {
	p := e.pkgs[dir]
	switch {
	case len(emb.Patterns) == 0:
		e.drop(dir)
	case p == nil || !slices.Equal(p.patterns, emb.Patterns) ||
		!slices.Equal(p.program.Patterns, emb.Patterns) || !maps.Equal(p.files, p.seen.embedded(emb.Files)):
		e.add(dir, emb, t0).remember(dir)
	}
}

// drop stops watching what the package in dir embeds.
func (e *embeds) drop(dir string) {
	if e.pkgs[dir] != nil {
		delete(e.pkgs, dir)
		e.all = nil
	}
}

// differs adds a reason to restart: file, embedded by the package in dir,
// changed or was added or removed.
func (e *embeds) differs(how, dir, file string) {
	e.why = append(e.why, "embedded file "+how+": "+e.shown(dir, file))
	e.files = append(e.files, embedName{dir, file})
}

// shown returns how to name file, embedded by the package in dir: like files in
// compile errors, relative to the working directory.
func (e *embeds) shown(dir, file string) string {
	file = filepath.FromSlash(file)
	if d, ok := e.of[dir]; ok {
		dir = d
	}
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, filepath.Join(dir, file)); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return file
}

// reasons returns how the files in the program differ from those on disk, a
// few lines at most.
func (e *embeds) reasons() []string {
	if len(e.why) == 0 && e.scan() { // saved with source files, and not looked at yet
		e.found()
		e.compare()
	}
	slices.Sort(e.why)
	e.why = slices.Compact(e.why) // two packages can embed the same file
	if len(e.why) <= 5 {
		return e.why
	}
	return append(slices.Clone(e.why[:4]), fmt.Sprintf("and %d more embedded files", len(e.why)-4))
}

// lookAtEmbeds is embeds.look for as long as hgo has time to spare until its
// next look at the source files.
func (r *runner) lookAtEmbeds(poll time.Duration) bool {
	t0 := time.Now()
	changed := r.embeds.look(t0.Add(r.watch.spare(poll)))
	r.watch.cost += time.Since(t0)
	return changed
}

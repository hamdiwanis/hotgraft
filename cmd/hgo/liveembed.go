package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A save that changes embedded files is patched into the program if it says that
// it can take that (reload.OnEmbedChange), or if the user says so with
// -live-embeds. hgo compiles the packages that embed the files again, which
// gives it what the compiler makes of them, and sends the agent what is new in
// their variables (agent/embeds.go).

func (f *buildFlags) liveEmbedsFlag(fs *flag.FlagSet) {
	fs.BoolVar(&f.embeds, "live-embeds", false, "put changed //go:embed files into the running program instead of restarting it: for programs that read them on each use; what they made of them before, such as parsed templates, stays")
}

// liveEmbeds is how the embedded files that changed get into the program.
type liveEmbeds struct {
	told bool              // the program hears of it, with a function or nil
	dirs map[string]string // the packages to compile for that, with the state of their files
	why  []string          // why it has to restart after all
}

// liveEmbeds finds out whether the files that changed can be patched in. It
// returns nil if there are none, or if neither the program nor the user wants
// that.
func (r *runner) liveEmbeds() (*liveEmbeds, error) {
	if len(r.embeds.files) == 0 {
		return nil, nil
	}
	// The program may have registered its function just now.
	resp, err := send(r.app.cmd.Process.Pid, proto.Request{CanEmbed: true, Instance: r.app.instance}, r.sigs)
	if err != nil {
		return nil, &refusedError{err}
	}
	if !resp.OK {
		return nil, needsRestart(resp.Error)
	}
	if !resp.OnEmbed && !r.flags.embeds {
		return nil, nil
	}
	l := &liveEmbeds{told: resp.OnEmbed, dirs: map[string]string{}}
	if !resp.CanEmbed {
		l.why = append(l.why, "the program's version of hotgraft, or of Go, can't change embedded files")
	}
	used := r.used()
	for _, f := range r.embeds.files {
		if _, ok := l.dirs[f.dir]; ok {
			continue
		}
		p, s := r.embeds.pkgs[f.dir], r.sessions[f.dir]
		l.dirs[f.dir] = p.state()
		switch {
		case s == nil || !used[f.dir]:
			l.why = append(l.why, "the package is no longer part of the program: "+relDir(f.dir))
		case s.cgo:
			l.why = append(l.why, s.cgoWhy)
		case p.wrote:
			l.why = append(l.why, "the program changed files that it embeds while it started: "+shortName(s.importPath))
		case !slices.Equal(p.program.Patterns, r.builder.Embeds(f.dir).Patterns):
			l.why = append(l.why, "embed patterns changed: "+shortName(s.importPath))
		}
	}
	return l, nil
}

// state returns the state of the package's files for l, if they can be patched
// in, else "".
func (l *liveEmbeds) state(dir string) string {
	if l == nil {
		return ""
	}
	return l.dirs[dir]
}

// embedding returns the variables that have the same //go:embed lines in the
// running code and in c: with others, they get files that did not change.
func (s *session) embedding(c *compiled) map[string]bool {
	if s.sources == nil || len(s.builder.Embeds(s.dir).Patterns) == 0 {
		return nil
	}
	was, same := diff.Embedding(s.sources), map[string]bool{}
	for v, patterns := range diff.Embedding(c.res.Sources) {
		if was[v] == patterns {
			same[v] = true
		}
	}
	return same
}

// can reports whether the files that changed are to be patched in.
func (l *liveEmbeds) can() bool { return l != nil && len(l.why) == 0 }

// state tells versions of the files apart, as of the last look. It is not "".
func (p *embedPkg) state() string {
	h := sha256.New()
	for _, f := range slices.Sorted(maps.Keys(p.seen.files)) {
		fmt.Fprintf(h, "%s %v\n", f, p.seen.files[f])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// changedIn makes the next compare look again if a file that one of the packages
// in dirs embeds changed since the last look.
func (e *embeds) changedIn(dirs []string) {
	for _, dir := range dirs {
		if p := e.pkgs[dir]; !e.dirty && p != nil && !cover(dir, p.patterns).equal(p.seen) {
			e.found()
		}
	}
}

// accept records that the program has the files of the package in dir as they
// were last seen.
func (e *embeds) accept(dir string, emb build.Embeds) {
	p := e.pkgs[dir]
	p.program, p.files, p.built = emb, p.seen.embedded(emb.Files), map[string]stamp{}
	for f := range p.files {
		p.built[f] = p.seen.files[f]
	}
	for f := range p.seen.files {
		p.left[f] = !p.files[f]
	}
	p.remember(dir)
}

// embedFiles returns the files that the edits put into the program, as they are
// shown, and sets compiled.files: what the program is told, by the import path of
// the package.
func (r *runner) embedFiles(edits []edit) []string {
	var files []string
	for _, e := range edits {
		e.c.files = nil
		if len(e.d.Embeds) == 0 {
			continue
		}
		pkg := e.c.res.ImportPath
		if r.embeds.of[e.c.s.dir] != "" {
			pkg = r.tests.pkg.path
		}
		for _, f := range r.embeds.files {
			if f.dir == e.c.s.dir {
				e.c.files, files = append(e.c.files, pkg+"/"+f.file), append(files, r.embeds.shown(f.dir, f.file))
			}
		}
	}
	return sortedOnce(files) // two packages can embed the same one
}

// checkEmbeds returns why the variables of e can't get their new files, if so.
// all and sessions are as for checkValues. What startup code made of the old
// ones is for the program to make again.
func checkEmbeds(e edit, all []edit, sessions []*session) error {
	if !slices.ContainsFunc(e.d.Embeds, diff.EmbedVar.Shrinks) {
		return nil
	}
	pointers, behind := pointersTo(e.c.s, all, sessions)
	var why []string
	for _, v := range e.d.Embeds {
		switch {
		case !v.Shrinks():
		case pointers.To(v.Value()):
			why = append(why, "embedded file got shorter, and code has a pointer to the variable: "+shortName(v.Name))
		case behind[v.Name]:
			why = append(why, "embedded file got shorter, and code that is no longer in the source may still use it: "+shortName(v.Name))
		}
	}
	if len(why) > 0 {
		return needsRestart(why...)
	}
	return nil
}

// embedRequest adds the variables of the edits to req, and writes what is new in
// them to the file data.
func embedRequest(req *proto.Request, edits []edit, data string) error {
	var all bytes.Buffer
	for _, e := range edits {
		for _, v := range e.d.Embeds {
			was := map[string]diff.EmbedFile{}
			for _, f := range v.Was {
				was[f.Name] = f
			}
			p := proto.Embed{Name: v.Name, Kind: v.Kind, Old: embedSum(v.Kind, v.Was), Shrinks: v.Shrinks()}
			for _, f := range v.Now {
				to := proto.EmbedFile{Name: f.Name, Size: int64(len(f.Data)), Hash: []byte(f.Hash), Off: -1}
				if old, ok := was[f.Name]; !ok || v.Kind != proto.EmbedFS || old.Hash != f.Hash || !bytes.Equal(old.Data, f.Data) {
					to.Off = int64(all.Len())
					all.Write(f.Data)
				}
				p.Files = append(p.Files, to)
			}
			req.Embeds = append(req.Embeds, p)
			req.PatchedVars = append(req.PatchedVars, v.Name)
		}
		req.EmbedFiles = append(req.EmbedFiles, e.c.files...)
	}
	if len(req.Embeds) == 0 {
		return nil
	}
	req.EmbedData, req.EmbedFiles = data, sortedOnce(req.EmbedFiles)
	return os.WriteFile(data, all.Bytes(), 0o600)
}

// embedSum is proto.EmbedSum for what the compiler laid out.
func embedSum(kind proto.EmbedKind, files []diff.EmbedFile) string {
	return proto.EmbedSum(func(yield func(proto.EmbedFile) bool) {
		for _, f := range files {
			hash := []byte(f.Hash)
			if kind != proto.EmbedFS {
				sum := sha256.Sum256(f.Data)
				hash = sum[:]
			}
			if !yield(proto.EmbedFile{Name: f.Name, Size: int64(len(f.Data)), Hash: hash}) {
				return
			}
		}
	})
}

// embedVars returns the names of the variables of d that get new files.
func embedVars(d *diff.Result) []string {
	var names []string
	for _, v := range d.Embeds {
		names = append(names, v.Name)
	}
	return names
}

// embedData is where embedRequest writes for a patch: beside one of its objects.
func embedData(edits []edit) string {
	return filepath.Join(filepath.Dir(edits[0].c.res.Object), "embedded")
}

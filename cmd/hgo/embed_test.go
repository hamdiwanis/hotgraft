package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

const embedMain = `package main

import "embed"

//go:embed web all:dot *.sql conf/app.json
var files embed.FS

func main() { _ = files }
`

// embedModule writes a program that embeds files, and makes its folder the
// working directory.
func embedModule(t *testing.T) string {
	t.Helper()
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"go.mod":          "module example.com/app\n\ngo 1.25\n",
		"main.go":         embedMain,
		"web/index.html":  "one",
		"web/sub/a.txt":   "a",
		"web/_draft.html": "draft",
		"web/.hidden":     "hidden",
		"web/mod/go.mod":  "module example.com/other\n",
		"web/mod/m.txt":   "m",
		"dot/.env":        "env",
		"schema.sql":      "schema",
		"notes.txt":       "notes",
		"conf/app.json":   "{}",
		"conf/other.json": "{}",
	} {
		write(t, filepath.Join(dir, filepath.FromSlash(name)), data)
	}
	t.Chdir(dir)
	return dir
}

// age makes everything in dir an hour old, as after a while of editing
// nothing.
func age(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		return os.Chtimes(p, old, old)
	}); err != nil {
		t.Fatal(err)
	}
}

// builtEmbeds returns the watcher of the program in dir, as if just started.
func builtEmbeds(t *testing.T, dir string) (*embeds, *build.Builder) {
	t.Helper()
	age(t, dir)
	b := &build.Builder{Go: filepath.Join(runtime.GOROOT(), "bin", "go")}
	t0 := time.Now()
	own, err := b.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &embeds{}
	e.builtFrom(b, slices.Collect(maps.Keys(own)), t0)
	if e.saved() || e.look(time.Now().Add(time.Minute)) {
		t.Fatal("nothing was saved, but the watcher found something")
	}
	e.remember()
	for _, p := range e.pkgs {
		p.sums() // a file saved before hgo has read it counts as changed
	}
	return e, b
}

// after does what hgo run does with a look at the files: it returns the
// reasons to restart. Of what the go command says only errors matter.
func (e *embeds) after(t *testing.T, b *build.Builder) (noticed bool, why []string, same bool) {
	t.Helper()
	if !e.look(time.Now().Add(time.Minute)) {
		return false, nil, false
	}
	for e.refresh() {
	}
	relist, same := e.compare()
	for _, dir := range relist {
		if _, err := b.Own(dir); err != nil {
			t.Fatal(err)
		}
	}
	e.resolve(b)
	return true, e.reasons(), same
}

func TestEmbeds(t *testing.T) {
	dir := embedModule(t)
	file := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	put := func(name, data string) func() { return func() { write(t, file(name), data) } }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const changed, added, removed = "embedded file changed: ", "embedded file added: ", "embedded file removed: "
	for _, tc := range []struct {
		name string
		do   func()
		want []string // reasons
		same bool     // a file was saved as it was
	}{
		{name: "nothing", do: func() {}},
		{name: "write in place", do: put("web/index.html", "two!"), want: []string{changed + "web/index.html"}},
		{name: "same size", do: put("web/index.html", "TWO!"), want: []string{changed + "web/index.html"}},
		{name: "same contents", do: put("web/index.html", "TWO!"), same: true},
		{name: "in a subfolder", do: put("web/sub/a.txt", "aa"), want: []string{changed + "web/sub/a.txt"}},
		{name: "named by a pattern", do: put("conf/app.json", "{1}"), want: []string{changed + "conf/app.json"}},
		{name: "beside one named by a pattern", do: put("conf/other.json", "{1}")},
		{name: "replaced by renaming", do: func() {
			write(t, file("web/index.html.tmp"), "three")
			must(os.Rename(file("web/index.html.tmp"), file("web/index.html")))
		}, want: []string{changed + "web/index.html"}},
		{name: "deleted and written again", do: func() {
			must(os.Remove(file("web/index.html")))
			write(t, file("web/index.html"), "three")
		}, same: true},
		{name: "added", do: put("web/new.html", "new"), want: []string{added + "web/new.html"}},
		{name: "empty folder", do: func() { must(os.MkdirAll(file("web/x/y"), 0o755)) }},
		{name: "added in that", do: put("web/x/y/z.txt", "z"), want: []string{added + "web/x/y/z.txt"}},
		{name: "added with its folder", do: put("web/n/z.txt", "z"), want: []string{added + "web/n/z.txt"}},
		{name: "removed", do: func() { must(os.Remove(file("web/new.html"))) }, want: []string{removed + "web/new.html"}},
		{name: "folder removed", do: func() { must(os.RemoveAll(file("web/x"))) }, want: []string{removed + "web/x/y/z.txt"}},
		{name: "renamed", do: func() { must(os.Rename(file("web/sub"), file("web/bus"))) },
			want: []string{added + "web/bus/a.txt", removed + "web/sub/a.txt"}},
		{name: "matched by a wildcard", do: put("more.sql", "more"), want: []string{added + "more.sql"}},
		{name: "not matched by a wildcard", do: func() { write(t, file("notes.txt"), "x"); write(t, file("notes2.txt"), "x") }},
		{name: "source file", do: put("main.go", embedMain+"\n// x\n")},
		{name: "beginning with _ or .", do: func() {
			write(t, file("web/_draft.html"), "x")
			write(t, file("web/_new.html"), "x")
			write(t, file("web/.hidden"), "x")
			write(t, file("web/.new/x.html"), "x")
		}},
		{name: "beginning with . under all:", do: func() { write(t, file("dot/.env"), "x"); write(t, file("dot/_new"), "x") },
			want: []string{added + "dot/_new", changed + "dot/.env"}},
		{name: "another module's", do: func() { write(t, file("web/mod/m.txt"), "x"); write(t, file("web/mod/new.txt"), "x") }},
		{name: "editors' files", do: func() {
			for _, f := range []string{"web/index.html~", "web/#index.html#", "web/4913", "dot/.#env", "dot/.env.swp", "dot/.git/x", "dot/.DS_Store", "x.sql~"} {
				write(t, file(f), "x")
			}
		}},
		{name: "many", do: func() {
			for i := range 9 {
				write(t, file(fmt.Sprintf("web/many%d", i)), "x")
			}
		}, want: []string{added + "web/many0", added + "web/many1", added + "web/many2", added + "web/many3", "and 5 more embedded files"}},
	} {
		e, b := builtEmbeds(t, dir)
		tc.do()
		_, why, same := e.after(t, b)
		for i := range tc.want {
			if strings.HasPrefix(tc.want[i], "embedded ") {
				tc.want[i] = filepath.FromSlash(tc.want[i])
			}
		}
		if !slices.Equal(why, tc.want) || same != tc.same {
			t.Errorf("%s: %q, saved as it was: %v; want %q, %v", tc.name, why, same, tc.want, tc.same)
		}
		if noticed, _, _ := e.after(t, b); noticed {
			t.Errorf("%s: noticed twice", tc.name)
		}
	}

	// go build embeds what editors left there. That it is not watched does
	// not count as removed.
	e, _ := builtEmbeds(t, dir)
	write(t, file("web/index.html"), "again")
	if !e.look(time.Now().Add(time.Minute)) || !e.refresh() {
		t.Fatal("a change beside editors' files: not noticed")
	}
	if relist, _ := e.compare(); relist != nil || !slices.Equal(e.why, []string{filepath.FromSlash(changed + "web/index.html")}) {
		t.Errorf("a change beside editors' files: %q, came or went in %q", e.why, relist)
	}
}

// Every file that go list reports is watched, whatever the pattern.
func TestCover(t *testing.T) {
	dir := embedModule(t)
	if err := os.RemoveAll(filepath.Join(dir, "web", "mod")); err != nil { // web/* would be an error
		t.Fatal(err)
	}
	for _, pattern := range []string{"web", "all:web", "web/*", "all:web/*", "web/*/a.txt", "*/sub", "we[b]/index.html",
		"web/sub/a.txt", "conf/app.json conf/*.json", "dot/.env", "dot/.*", "*.sql", "`web/index.html` \"conf\""} {
		write(t, filepath.Join(dir, "main.go"), strings.Replace(embedMain, "web all:dot *.sql conf/app.json", pattern, 1))
		b := &build.Builder{Go: filepath.Join(runtime.GOROOT(), "bin", "go")}
		if _, err := b.Load(dir); err != nil {
			t.Fatal(err)
		}
		emb := b.Embeds(dir)
		c := cover(dir, emb.Patterns)
		for _, f := range emb.Files {
			if !c.files[f].there {
				t.Errorf("%s: %s is not watched", pattern, f)
			}
		}
		var more []string
		for f, st := range c.files {
			if st.there && !slices.Contains(emb.Files, f) {
				more = append(more, f)
			}
		}
		if len(emb.Files) == 0 || more != nil {
			t.Errorf("%s: watched, but not embedded: %q", pattern, more)
		}
	}
}

// A file saved while the program is built is not in the program, or hgo does
// not know whether it is.
func TestEmbedsDuringBuild(t *testing.T) {
	dir := embedModule(t)
	index := filepath.Join(dir, "web", "index.html")
	b := &build.Builder{Go: filepath.Join(runtime.GOROOT(), "bin", "go")}
	age(t, dir)
	e := &embeds{}
	for _, tc := range []struct {
		name string
		do   func()
		want bool
	}{
		{"changed during the first build", func() { write(t, index, "two") }, true},
		{"nothing", func() {}, false},
		{"changed", func() { write(t, index, "three") }, true},
		{"added", func() { write(t, filepath.Join(dir, "web", "new.html"), "new") }, true},
		{"removed", func() { os.Remove(filepath.Join(dir, "web", "new.html")) }, true},
		{"replaced by an older file", func() { write(t, index, "four"); age(t, dir) }, true},
		{"nothing again", func() {}, false},
	} {
		t0 := time.Now().Add(-time.Minute) // clocks differ
		e.begin()
		tc.do()
		own, err := b.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		e.builtFrom(b, slices.Collect(maps.Keys(own)), t0)
		if got := e.saved(); got != tc.want {
			t.Errorf("%s: saved = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What a program does to its files when it starts is not a save. What comes
// later is.
func TestEmbedsStarted(t *testing.T) {
	dir := embedModule(t)
	in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	b := &build.Builder{Go: filepath.Join(runtime.GOROOT(), "bin", "go")}
	age(t, dir)
	own, err := b.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &embeds{}
	e.builtFrom(b, slices.Collect(maps.Keys(own)), time.Now())
	e.remember()
	for _, p := range e.pkgs {
		p.sums() // of what is there now
	}
	if got := e.started(); len(got) > 0 {
		t.Errorf("nothing changed: %q", got)
	}
	write(t, in("web/index.html"), "two")
	write(t, in("schema.sql"), "schema") // the same
	write(t, in("web/new.html"), "new")
	write(t, in("web/_draft.html"), "not embedded")
	if err := os.Remove(in("web/sub/a.txt")); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join("web", "index.html"), filepath.Join("web", "new.html"), filepath.Join("web", "sub", "a.txt")}
	if got := e.started(); !slices.Equal(got, want) {
		t.Errorf("started: %q, want %q", got, want)
	}
	check := func(what string, wantWhy ...string) {
		t.Helper()
		if _, why, _ := e.after(t, b); !slices.Equal(why, wantWhy) {
			t.Errorf("%s: %q, want %q", what, why, wantWhy)
		}
	}
	check("then nothing")
	write(t, in("conf/app.json"), "{ }")
	check("a save", "embedded file changed: "+filepath.Join("conf", "app.json"))
	write(t, in("conf/app.json"), "{}")
	write(t, in("web/index.html"), "three")
	write(t, in("web/other.html"), "other")
	check("saves of the same files", "embedded file added: "+filepath.Join("web", "other.html"), "embedded file changed: "+filepath.Join("web", "index.html"))
}

// A pattern can ask for a file that is still to be written.
func TestEmbedsExpect(t *testing.T) {
	dir := embedModule(t)
	e, b := builtEmbeds(t, dir)
	write(t, filepath.Join(dir, "main.go"), strings.Replace(embedMain, "web ", "web new/a.txt ", 1))
	if _, err := b.Own(dir); err == nil {
		t.Fatal("go list accepts a pattern without a file")
	}
	patterns := []string{"*.sql", "all:dot", "conf/app.json", "new/a.txt", "web"}
	e.expect(map[string][]string{dir: patterns, filepath.Join(dir, "conf"): nil}, time.Now())
	if noticed, _, _ := e.after(t, b); noticed {
		t.Fatal("nothing was saved, but the watcher found something")
	}
	write(t, filepath.Join(dir, "new", "a.txt"), "a")
	if !e.look(time.Now().Add(time.Minute)) || !e.refresh() {
		t.Fatal("the missing file: not noticed")
	}
	if relist, _ := e.compare(); !slices.Equal(relist, []string{dir}) {
		t.Fatalf("packages to look at again: %q", relist)
	}
	// Whether the new pattern's variable can be patched in is for the diff.
	if _, err := b.Own(dir); err != nil {
		t.Fatal(err)
	}
	if e.resolve(b); e.why != nil {
		t.Errorf("reasons to restart: %q", e.why)
	}
	e.patched(dir, b.Embeds(dir), time.Now().Add(time.Minute))
	e.pkgs[dir].sums() // reads the files, which the test removes
	if p := e.pkgs[dir]; !slices.Equal(p.program.Patterns, patterns) || !slices.Contains(p.program.Files, "new/a.txt") {
		t.Errorf("after the patch: %+v", p.program)
	}
	e.patched(dir, build.Embeds{}, time.Now())
	if len(e.pkgs) != 0 {
		t.Error("the package embeds nothing any more, but is watched")
	}
}

// With thousands of files, a look checks only some of them; the next goes on.
func TestEmbedsInTurn(t *testing.T) {
	dir := t.TempDir()
	emb := build.Embeds{Patterns: []string{"web"}}
	for i := range 100 {
		f := fmt.Sprintf("web/%d.txt", i)
		write(t, filepath.Join(dir, filepath.FromSlash(f)), "x")
		emb.Files = append(emb.Files, f)
	}
	age(t, dir)
	e := &embeds{}
	e.add(dir, emb, time.Now())
	for range 5 {
		if e.look(time.Time{}) {
			t.Fatal("nothing was saved, but the watcher found something")
		}
	}
	if e.next != 5 || len(e.all) != 101 {
		t.Errorf("5 looks without time checked %d of %d files", e.next, len(e.all))
	}
	// The one that was checked just now.
	if e.all[e.next].dir != nil {
		e.look(time.Time{})
	}
	if err := os.WriteFile(e.all[e.next].path, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 1; !e.look(time.Time{}); i++ {
		if i > len(e.all) {
			t.Fatal("not noticed after a full turn")
		}
	}

	// Something that writes all the time does not hold up hgo.
	e.since = time.Now().Add(-time.Minute)
	if e.refresh() {
		t.Error("still waiting for the files to settle after a minute")
	}
}

func TestContents(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	write(t, a, strings.Repeat("x", 100_000))
	write(t, b, strings.Repeat("x", 100_000))
	x, err1 := contents(a)
	y, err2 := contents(b)
	if err := errors.Join(err1, err2); err != nil || x != y {
		t.Errorf("same contents: %x, %x (%v)", x, y, err)
	}
	write(t, b, strings.Repeat("x", 99_999)+"y")
	if y, _ = contents(b); x == y {
		t.Error("other contents, same sum")
	}
	if _, err := contents(filepath.Join(dir, "c")); err == nil {
		t.Error("no error without a file")
	}
}

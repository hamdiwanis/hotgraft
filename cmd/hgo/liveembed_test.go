package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// After a patch that put the files into the program they are those that the next
// save is compared with.
func TestEmbedsAccept(t *testing.T) {
	dir := embedModule(t)
	e, b := builtEmbeds(t, dir)
	in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	names := func() (out []string) {
		for _, f := range e.files {
			if f.dir != dir {
				t.Errorf("a file of %s", f.dir)
			}
			out = append(out, f.file)
		}
		return sortedOnce(out)
	}
	state := func() string { return e.pkgs[dir].state() }
	first := state()
	write(t, in("web/index.html"), "three")
	write(t, in("web/new.html"), "new")
	if err := os.Remove(in("web/sub/a.txt")); err != nil {
		t.Fatal(err)
	}
	e.after(t, b)
	if want := []string{"web/index.html", "web/new.html", "web/sub/a.txt"}; !slices.Equal(names(), want) {
		t.Errorf("files: %q, want %q", names(), want)
	}
	second := state()
	if first == second || first == "" {
		t.Errorf("states: %q and %q", first, second)
	}
	// Until they are in the program, they differ from it.
	write(t, in("schema.sql"), "other")
	e.after(t, b)
	if len(names()) != 4 || state() == second {
		t.Errorf("one more: %q", names())
	}
	if e.changedIn([]string{dir, "elsewhere"}); e.dirty {
		t.Error("nothing was saved since")
	}
	e.accept(dir, b.Embeds(dir))
	e.why, e.files = nil, nil
	if noticed, why, _ := e.after(t, b); noticed || len(why) > 0 {
		t.Errorf("they are in the program now: %q", why)
	}
	e.pkgs[dir].sums()
	write(t, in("web/new.html"), "new") // as it was
	if _, why, same := e.after(t, b); !same || len(why) > 0 {
		t.Errorf("saved as it was: %q", why)
	}
	write(t, in("web/new.html"), "newer")
	if e.changedIn([]string{dir}); !e.dirty {
		t.Error("a save went unnoticed")
	}
	if _, why, _ := e.after(t, b); !slices.Equal(why, []string{"embedded file changed: " + filepath.Join("web", "new.html")}) {
		t.Errorf("another save: %q", why)
	}

	// What the program did to its files when it started makes them unknown.
	if e.pkgs[dir].wrote {
		t.Error("the program wrote nothing")
	}
	write(t, in("web/index.html"), "log")
	if e.started(); !e.pkgs[dir].wrote || len(e.files) > 0 {
		t.Errorf("the program wrote to a file: %v, %q", e.pkgs[dir].wrote, e.files)
	}

	// Files of the made-up package of hgo test are where the others are.
	e.of = map[string]string{dir + "_test": dir}
	if got, want := e.shown(dir+"_test", "web/index.html"), filepath.Join("web", "index.html"); got != want {
		t.Errorf("shown as %s, want %s", got, want)
	}
}

// Only what the program does not have goes to the agent.
func TestEmbedRequest(t *testing.T) {
	file := func(name, data, hash string) diff.EmbedFile {
		return diff.EmbedFile{Name: name, Data: []byte(data), Hash: hash}
	}
	edits := []edit{
		{&compiled{files: []string{"app/web/b", "app/web/a"}}, &diff.Result{Embeds: []diff.EmbedVar{
			{Name: "main.files", Kind: proto.EmbedFS,
				Was: []diff.EmbedFile{file("web/", "", "0"), file("web/a", "one", "1"), file("web/b", "two", "2"), file("web/c", "gone", "3")},
				Now: []diff.EmbedFile{file("web/", "", "0"), file("web/a", "uno", "4"), file("web/b", "two", "2"), file("web/d", "new", "5")}},
			{Name: "main.page", Kind: proto.EmbedString, Was: []diff.EmbedFile{file("", "long", "")}, Now: []diff.EmbedFile{file("", "s", "")}},
		}}},
		{&compiled{files: []string{"app/lib/web/a", "app/web/a"}}, &diff.Result{Embeds: []diff.EmbedVar{
			{Name: "app/lib.raw", Kind: proto.EmbedBytes, Was: []diff.EmbedFile{file("", "x", "")}, Now: []diff.EmbedFile{file("", "x", "")}},
		}}},
		{&compiled{}, &diff.Result{}},
	}
	data := filepath.Join(t.TempDir(), "data")
	var req proto.Request
	if err := embedRequest(&req, edits[2:], data); err != nil || req.EmbedData != "" || len(req.Embeds) > 0 {
		t.Errorf("without files: %+v, %v", req, err)
	}
	if err := embedRequest(&req, edits, data); err != nil {
		t.Fatal(err)
	}
	if want := []string{"app/lib/web/a", "app/web/a", "app/web/b"}; !slices.Equal(req.EmbedFiles, want) {
		t.Errorf("files: %q, want %q", req.EmbedFiles, want)
	}
	if want := []string{"main.files", "main.page", "app/lib.raw"}; !slices.Equal(req.PatchedVars, want) || len(req.Embeds) != 3 {
		t.Fatalf("variables: %q, want %q", req.PatchedVars, want)
	}
	all, err := os.ReadFile(req.EmbedData)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range req.Embeds {
		for _, f := range v.Files {
			is := "kept"
			if f.Off >= 0 {
				is = string(all[f.Off:][:f.Size])
			}
			got = append(got, f.Name+"="+is)
		}
	}
	if want := []string{"web/=kept", "web/a=uno", "web/b=kept", "web/d=new", "=s", "=x"}; !slices.Equal(got, want) {
		t.Errorf("contents: %q, want %q", got, want)
	}
	if !req.Embeds[1].Shrinks || req.Embeds[0].Shrinks || req.Embeds[2].Shrinks {
		t.Error("only the string gets shorter")
	}
	// What the agent works out for the variables (TestEmbeds there).
	sum := sha256.Sum256([]byte("long"))
	want := proto.EmbedSum(slices.Values([]proto.EmbedFile{{Size: 4, Hash: sum[:]}}))
	if req.Embeds[1].Old != want || req.Embeds[0].Old == req.Embeds[1].Old || bytes.Contains(all, []byte("two")) {
		t.Errorf("sums: %q, %q", req.Embeds[0].Old, req.Embeds[1].Old)
	}
}

// A string that gets shorter stays if code may hold its address.
func TestCheckEmbeds(t *testing.T) {
	v := diff.EmbedVar{Name: "main.page", Kind: proto.EmbedString, Was: []diff.EmbedFile{{Data: []byte("long")}}, Now: []diff.EmbedFile{{Data: []byte("s")}}}
	longer := v
	longer.Was, longer.Now = v.Now, v.Was
	behind := func(names ...string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	for _, tc := range []struct {
		name string
		v    diff.EmbedVar
		s    *session
		want bool
	}{
		{"shorter", v, &session{}, true},
		{"old code may use it", v, &session{behind: behind("main.page")}, false},
		{"old code may use another", v, &session{behind: behind("main.other")}, true},
		{"longer", longer, &session{behind: behind("main.page")}, true},
	} {
		e := edit{&compiled{s: tc.s, res: &build.Result{}}, &diff.Result{Embeds: []diff.EmbedVar{tc.v}}}
		if err := checkEmbeds(e, []edit{e}, []*session{tc.s}); (err == nil) != tc.want {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

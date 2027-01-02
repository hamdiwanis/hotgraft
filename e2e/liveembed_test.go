//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// liveServer is a program that makes a page of the files it embeds when it
// starts, and again when hgo tells it that they changed. The file web/mode says
// what else it does then. The page ends with what it was told since its start.
func liveServer(version, decls string) string {
	return serve("\t\"embed\"\n\t\"io/fs\"\n\t\"strings\"\n\t\"sync/atomic\"\n\n\t\"example.com/app/mail\"\n\t\"github.com/hamdiwanis/hotgraft/reload\"", version+`, page.Load(), title, string(raw), mail.Greeting, told.Load()`, `
//go:embed web
var files embed.FS

//go:embed title.txt
var title string

//go:embed title.txt
var raw []byte

var page, told atomic.Value

func list() (s string) {
	_ = fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && p != "web/mode" {
			data, _ := files.ReadFile(p)
			s += p + "=" + string(data) + ";"
		}
		return err
	})
	return s
}

func changed(names []string) bool {
	mode, _ := files.ReadFile("web/mode")
	switch string(mode) {
	case "no":
		return false
	case "panic":
		panic("a mistake")
	case "own":
		title = "mine"
	}
	page.Store(list())
	told.Store(strings.ReplaceAll(strings.Join(names, ","), "example.com/app/", ""))
	return true
}

func init() {
	page.Store(list())
	told.Store("-")
	reload.OnEmbedChange(changed)
}
`+decls)
}

// liveModule is a go.mod for a program that imports reload.
func liveModule() string {
	return "module example.com/app\n\ngo 1.25\n\nrequire github.com/hamdiwanis/hotgraft v0.0.0\n\nreplace github.com/hamdiwanis/hotgraft => " + filepath.ToSlash(root) + "\n"
}

// TestEmbedLive changes the embedded files of a program that can take that.
func TestEmbedLive(t *testing.T) {
	s := startOne(t, map[string]string{
		"go.mod":            liveModule(),
		"main.go":           liveServer(`"v1"`, ""),
		"web/a.txt":         "1",
		"web/sub/b.txt":     "2",
		"web/mode":          "",
		"title.txt":         "title",
		"mail/mail.go":      "package mail\n\nimport _ \"embed\"\n\n//go:embed greeting.txt\nvar Greeting string\n",
		"mail/greeting.txt": "hello",
	})
	// live checks that hgo patched the save, and the line in which it says so.
	live := func(name string, files map[string]string, line, page string) {
		t.Helper()
		from := len(s.Log())
		step(t, s, name, files, Patched, page)
		if log := s.Log()[from:]; !regexp.MustCompile(`(?m)^hgo ✓ patched `+line+` · .*$`).MatchString(log) || strings.Contains(log, "stays as it was") {
			t.Errorf("%s: no line %q, or more than that:\n%s", name, line, log)
		}
	}
	// restarts checks the reasons for a restart, regular expressions.
	restarts := func(name string, files map[string]string, page string, reasons ...string) {
		t.Helper()
		restarted(t, s, name, func() { save(t, s, files) }, strings.Join(reasons, `\n      `), page)
	}

	live("a file", map[string]string{"web/a.txt": "one"}, `web.a\.txt`, "v1 web/a.txt=one;web/sub/b.txt=2; title title hello web/a.txt")
	live("files of two packages, in variables of each kind", map[string]string{"title.txt": "a longer title", "mail/greeting.txt": "hi"},
		`mail.greeting\.txt, title\.txt`, "v1 web/a.txt=one;web/sub/b.txt=2; a longer title a longer title hi mail/greeting.txt,title.txt")
	live("a file added", map[string]string{"web/new/c.txt": "3"}, `web.new.c\.txt`, "v1 web/a.txt=one;web/new/c.txt=3;web/sub/b.txt=2; a longer title a longer title hi web/new/c.txt")
	if err := os.RemoveAll(filepath.Join(s.dir, "web", "sub")); err != nil {
		t.Fatal(err)
	}
	live("and one removed", nil, `web.sub.b\.txt`, "v1 web/a.txt=one;web/new/c.txt=3; a longer title a longer title hi web/sub/b.txt")
	live("shorter than before", map[string]string{"title.txt": "t", "web/a.txt": ""}, `title\.txt, web.a\.txt`, "v1 web/a.txt=;web/new/c.txt=3; t t hi title.txt,web/a.txt")
	live("with Go code", map[string]string{"main.go": liveServer(`"v2"`, ""), "web/a.txt": "two"}, `main\.handler, web.a\.txt`, "v2 web/a.txt=two;web/new/c.txt=3; t t hi web/a.txt")
	live("Go code alone", map[string]string{"main.go": liveServer(`"v3"`, "")}, `main\.handler`, "v3 web/a.txt=two;web/new/c.txt=3; t t hi web/a.txt")
	save(t, s, map[string]string{"web/a.txt": "two"})
	if v, detail := s.Verdict(); v != NoChange {
		t.Errorf("the same contents: %s %s", v, detail)
	}
	if log := s.Log(); strings.Contains(log, "restarting") || strings.Count(log, "hgo › building") != 1 {
		t.Fatalf("hgo restarted the program:\n%s", log)
	}

	// Code that can't be patched is a reason of its own.
	const types = "type shape struct{ A, B int }\n\nvar held = []shape{{1, 2}}\n"
	live("another variable", map[string]string{"main.go": liveServer(`"v4", len(held)`, types), "web/a.txt": "3"}, `.*web.a\.txt`, "v4 1 web/a.txt=3;web/new/c.txt=3; t t hi web/a.txt")
	restarts("code that can't be patched", map[string]string{"main.go": liveServer(`"v5", len(held)`, strings.Replace(types, "A, B int", "B, A int", 1)), "web/a.txt": "4"},
		"v5 1 web/a.txt=4;web/new/c.txt=3; t t hi -", `embedded file changed: web.a\.txt`, `.*shape.*`)
	// A new variable would get its value before the files are in place.
	restarts("a new variable made of a file", map[string]string{"main.go": liveServer(`"v6", made`, "var made = len(list())\n"), "web/a.txt": "55"},
		"v6 29 web/a.txt=55;web/new/c.txt=3; t t hi -", `embedded file changed: web.a\.txt`, `embedded files changed, and new code has to be initialized before: main\.made`)
	fewer := func(src string) string {
		return strings.Replace(src, "//go:embed web\n", "//go:embed web/a.txt web/mode\n", 1)
	}
	restarts("other patterns", map[string]string{"main.go": fewer(liveServer(`"v6"`, "")), "web/a.txt": "6"},
		"v6 web/a.txt=6; t t hi -", `embedded file changed: web.a\.txt`, `embed patterns changed: app`)

	// What the program says.
	const why = "a function registered with reload.OnEmbedChange "
	restarts("the function returns false", map[string]string{"web/mode": "no"}, "v6 web/a.txt=6; t t hi -", `embedded file changed: web.mode`, why+"returned false")
	restarts("it panics", map[string]string{"web/mode": "panic"}, "v6 web/a.txt=6; t t hi -", `embedded file changed: web.mode`, why+"panicked")
	if !strings.Contains(s.Log(), "\nhotgraft: a function registered with reload.OnEmbedChange panicked: a mistake\n") {
		t.Errorf("the panic is not reported:\n%s", s.Log())
	}
	live("it can again", map[string]string{"web/mode": "own"}, `web.mode`, "v6 web/a.txt=6; mine t hi web/mode")
	restarts("the program set the variable", map[string]string{"title.txt": "theirs"}, "v6 web/a.txt=6; theirs theirs hi -",
		`embedded file changed: title\.txt`, `embedded file changed, but the program has changed the variable: main\.title`)
	// Whoever has a pointer to the variable may have read its length already.
	live("a pointer to it", map[string]string{"main.go": fewer(liveServer(`"v7", *at`, "var at = &title\n")), "title.txt": "longer now", "web/mode": ""},
		`.*title\.txt, web.mode`, "v7 longer now web/a.txt=6; longer now longer now hi title.txt,web/mode")
	restarts("shorter then", map[string]string{"title.txt": "short"}, "v7 short web/a.txt=6; short short hi -",
		`embedded file changed: title\.txt`, `embedded file got shorter, and code has a pointer to the variable: main\.title`)
}

// TestEmbedLiveNew: packages and variables with embedded files that come with a
// patch get new ones like the others.
func TestEmbedLiveNew(t *testing.T) {
	prog := func(imports, value, decls string) string {
		return serve(imports+"\n\t\"github.com/hamdiwanis/hotgraft/reload\"", value, decls+"\nfunc init() { reload.OnEmbedChange(nil) }\n")
	}
	s := startOne(t, map[string]string{"go.mod": liveModule(), "main.go": prog("", `"none"`, "")})
	lib := "package tmpl\n\nimport \"embed\"\n\n//go:embed html\nvar html embed.FS\n\n//go:embed html/page.html\nvar page string\n\nfunc Page() string {\n\tb, err := html.ReadFile(\"html/page.html\")\n\treturn string(b) + page + fmt.Sprint(err)\n}\n"
	lib = strings.Replace(lib, "import \"embed\"", "import (\n\t\"embed\"\n\t\"fmt\"\n)", 1)
	step(t, s, "a package", map[string]string{"tmpl/tmpl.go": lib, "tmpl/html/page.html": "one",
		"main.go": prog("\t\"example.com/app/tmpl\"", "tmpl.Page()", "")}, Patched, "oneone<nil>")
	step(t, s, "its file", map[string]string{"tmpl/html/page.html": "three"}, Patched, "threethree<nil>")
	step(t, s, "a variable", map[string]string{"more.txt": "+more",
		"main.go": prog("\t_ \"embed\"\n\n\t\"example.com/app/tmpl\"", "tmpl.Page()+more", "//go:embed more.txt\nvar more string\n")}, Patched, "threethree<nil>+more")
	step(t, s, "its file", map[string]string{"more.txt": "+x", "tmpl/html/page.html": "four"}, Patched, "fourfour<nil>+x")
	step(t, s, "and the code that uses both", map[string]string{"more.txt": "+even more", "tmpl/html/page.html": "5",
		"main.go": prog("\t_ \"embed\"\n\n\t\"example.com/app/tmpl\"", "more+tmpl.Page()", "//go:embed more.txt\nvar more string\n")}, Patched, "+even more55<nil>")
	if strings.Contains(s.Log(), "restarting") {
		t.Errorf("hgo restarted the program:\n%s", s.Log())
	}
	// The next start has the same.
	restarted(t, s, "a restart", func() {
		save(t, s, map[string]string{"main.go": prog("\t_ \"embed\"\n\n\t\"example.com/app/tmpl\"", "more+tmpl.Page(), fixed", "//go:embed more.txt\nvar more string\n\nvar fixed int\n\nfunc init() { fixed = 7 }\n")})
	}, "initialization changed.*", "+even more55<nil> 7")
}

// TestEmbedLiveFlag: hgo run -live-embeds does it for a program that says
// nothing, and tells once what that means.
func TestEmbedLiveFlag(t *testing.T) {
	files := map[string]string{
		"go.mod":            "module example.com/app\n\ngo 1.25\n",
		"main.go":           strings.Replace(embedServer(`"v1"`), ", page, ", ", page, list(), ", 1),
		"web/a.txt":         "1",
		"conf/.env":         "3",
		"mail/mail.go":      "package mail\n\nimport _ \"embed\"\n\n//go:embed greeting.txt\nvar Greeting string\n",
		"mail/greeting.txt": "hello",
	}
	s := startFlags(t, files, "-live-embeds", "-json")
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	const note = "\n      what the program made of embedded files before, such as parsed templates, stays as it was\n"
	const was = "conf/.env=3;web/a.txt=1;"
	step(t, s, "a file", map[string]string{"web/a.txt": "2"}, Patched, "v1 "+was+" conf/.env=3;web/a.txt=2; hello")
	e := nextEvent(t, s, "patched")
	if fmt.Sprint(e.Functions, e.Variables, e.Files) != "[] [main.files] ["+filepath.FromSlash("web/a.txt")+"]" {
		t.Errorf("event: %+v", e)
	}
	waitFor(t, "hgo says what stays", func() bool { return strings.Contains(s.Log(), note) })
	step(t, s, "two files", map[string]string{"web/b.txt": "4", "mail/greeting.txt": "hi"}, Patched, "v1 "+was+" conf/.env=3;web/a.txt=2;web/b.txt=4; hi")
	e = nextEvent(t, s, "patched")
	if fmt.Sprint(e.Functions, e.Variables, e.Files) != "[] [example.com/app/mail.Greeting main.files] ["+filepath.FromSlash("mail/greeting.txt web/b.txt")+"]" {
		t.Errorf("event: %+v", e)
	}
	if n := strings.Count(s.Log(), note); n != 1 {
		t.Errorf("hgo said %d times what stays:\n%s", n, s.Log())
	}
}

// TestEmbedLiveBusy changes files under load: each page has all of an old state
// or all of a new one of each file.
func TestEmbedLiveBusy(t *testing.T) {
	prog := serve("\t\"embed\"\n\t\"strings\"", "check()", `
//go:embed web
var files embed.FS

//go:embed web/a.txt
var text string

func check() string {
	for range 200 {
		b, err := files.ReadFile("web/a.txt")
		if s := string(b); err != nil || strings.Trim(s, s[:1]) != "" {
			return "torn: " + s + fmt.Sprint(err)
		}
		if s := text; strings.Trim(s, s[:1]) != "" {
			return "torn: " + s
		}
		ents, err := files.ReadDir("web")
		if err != nil || len(ents) == 0 || ents[0].Name() != "a.txt" {
			return fmt.Sprint("torn: ", ents, err)
		}
	}
	return "fine"
}
`)
	s := startFlags(t, map[string]string{"main.go": prog, "web/a.txt": "a"}, "-live-embeds")
	stop := make(chan bool)
	var wg sync.WaitGroup
	// Each goroutine keeps its connection: Windows runs out of ports otherwise.
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 8}}
	defer c.CloseIdleConnections()
	page := func() string {
		resp, err := c.Get(s.base + "/")
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if got := page(); got != "fine\n" {
					t.Errorf("the page is %q", got)
					return
				}
			}
		})
	}
	for i := range 20 {
		// Longer each time: a shorter string has to wait for its readers.
		files := map[string]string{"web/a.txt": strings.Repeat(string(rune('a'+i%26)), 10*(i+1))}
		for j := range i % 5 {
			files[fmt.Sprintf("web/more/%d/%d.txt", i, j)] = "x"
		}
		save(t, s, files)
		if v, detail := s.Verdict(); v != Patched {
			t.Errorf("%d: %s %s", i, v, detail)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
}

// TestEmbedLiveCgo: a package that uses cgo gets its files like others, if code in
// it can be patched at all.
func TestEmbedLiveCgo(t *testing.T) {
	if out, err := exec.Command(goBin(), "env", "CGO_ENABLED").Output(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Skip("cgo is disabled")
	}
	lib := func(name, c, use string) string {
		return "package " + name + "\n\n" + c + "import \"C\"\n\nimport _ \"embed\"\n\n//go:embed a.txt\nvar text string\n\nfunc Text() string { return text }\n\n" + use
	}
	files := map[string]string{
		"go.mod":       "module example.com/app\n\ngo 1.25\n",
		"main.go":      serve("\t\"example.com/app/back\"\n\t\"example.com/app/lib\"", "lib.Text(), lib.Add(), back.Text(), back.Call()", ""),
		"lib/lib.go":   lib("lib", "// static int add(int a, int b) { return a + b; }\n", "func Add() int { return int(C.add(1, 2)) }\n"),
		"lib/a.txt":    "one",
		"back/back.go": lib("back", "// extern int goTen(int);\n// static int call(int n) { return goTen(n); }\n", "func Call() int { return int(C.call(3)) }\n"),
		"back/exp.go":  "package back\n\nimport \"C\"\n\n//export goTen\nfunc goTen(n C.int) C.int { return 10 * n }\n",
		"back/a.txt":   "1",
	}
	probe := t.TempDir()
	writeFiles(t, probe, files)
	if err := run(probe, goBin(), "build", "-o", filepath.Join(t.TempDir(), "probe"+exe), "."); err != nil {
		t.Skipf("no working C toolchain: %v", err)
	}
	s := startFlags(t, files, "-live-embeds")
	step(t, s, "a file", map[string]string{"lib/a.txt": "two"}, Patched, "two 3 1 30")
	restarted(t, s, "a package with //export", func() { save(t, s, map[string]string{"back/a.txt": "2"}) },
		`embedded file changed: back.a\.txt\n      .*//export.*`, "two 3 2 30")
}

// TestEmbedLiveSaving: a program that writes to a file that it embeds all the
// time restarts, as it does without -live-embeds.
func TestEmbedLiveSaving(t *testing.T) {
	s := startFlags(t, map[string]string{"data/log.txt": "00000000", "main.go": serve("\t\"embed\"\n\t\"time\"", `"fine"`, `
//go:embed data
var data embed.FS

func init() {
	http.HandleFunc("/write", func(w http.ResponseWriter, r *http.Request) {
		go func() {
			// In place, but never empty: it would be that often, and so the same.
			// A new file in its place has to wait for the disk if that is busy.
			for i := 0; ; i++ {
				if f, err := os.OpenFile("data/log.txt", os.O_WRONLY, 0); err == nil {
					_, _ = f.WriteAt(fmt.Appendf(nil, "%08d", i), 0)
					_ = f.Close()
				}
				time.Sleep(time.Millisecond)
			}
		}()
	})
}
`)}, "-live-embeds")
	s.Get("/write")
	for try := 1; ; try++ { // on a busy machine, the file may stay for long enough
		v, detail := s.Verdict()
		if v == Restart {
			break
		}
		if v != Patched || try == 10 {
			t.Fatalf("%s %s, want a restart", v, detail)
		}
	}
	because(t, s, "embedded files change all the time")
	step(t, s, "after it", map[string]string{"data/log.txt": "mine"}, Patched, "fine")
}

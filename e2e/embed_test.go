//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// embedServer is a program that lists the files it embeds. It reads them once,
// when it starts, as most programs do.
func embedServer(version string) string {
	return serve("\t\"embed\"\n\t\"io/fs\"\n\t\"strings\"\n\n\t\"example.com/app/mail\"", version+", page, mail.Greeting", `
//go:embed web all:conf/*
var files embed.FS

var page = list()

func list() (s string) {
	_ = fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(p, "web/many/") {
			data, _ := files.ReadFile(p)
			s += p + "=" + string(data) + ";"
		}
		return err
	})
	return s
}
`)
}

// restarted checks that hgo restarted the program for the reason, a regular
// expression, and that the page is what the new files make it.
func restarted(t *testing.T, s *Session, name string, do func(), reason, page string) {
	t.Helper()
	from := len(s.Log())
	do()
	if v, detail := s.Verdict(); v != Restart {
		t.Fatalf("%s: %s %s, want a restart", name, v, detail)
	}
	if log := s.Log()[from:]; !regexp.MustCompile(`(?m)^hgo ↻ restarting \(state is lost\)\n      ` + reason + `$`).MatchString(log) {
		t.Errorf("%s: no line %q under the restart:\n%s", name, reason, log)
	}
	if got := s.Body("/"); got != page+"\n" {
		t.Fatalf("%s: the page is %q, want %q", name, got, page)
	}
}

// TestEmbed saves embedded files of two packages, among thousands of others.
func TestEmbed(t *testing.T) {
	files := map[string]string{
		"main.go":           embedServer(`"v1"`),
		"web/a.txt":         "1",
		"web/sub/b.txt":     "2",
		"conf/.env":         "3",
		"mail/mail.go":      "package mail\n\nimport _ \"embed\"\n\n//go:embed greeting.txt\nvar Greeting string\n",
		"mail/greeting.txt": "hello",
		"notes.txt":         "not embedded",
	}
	for i := range 3000 {
		files[fmt.Sprintf("web/many/%d/%d.txt", i%30, i)] = fmt.Sprint(i)
	}
	s := startOne(t, files)
	put := func(files map[string]string) func() { return func() { save(t, s, files) } }
	remove := func(files ...string) func() {
		return func() {
			for _, f := range files {
				if err := os.Remove(filepath.Join(s.dir, f)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	quiet := func(name string, do func()) {
		t.Helper()
		do()
		if l, ok := s.Wait(verdictLine, time.Second); ok {
			t.Errorf("%s: %s", name, l)
		}
	}

	restarted(t, s, "file in a subfolder", put(map[string]string{"web/sub/b.txt": "two"}),
		`embedded file changed: web.sub.b\.txt`, "v1 conf/.env=3;web/a.txt=1;web/sub/b.txt=two; hello")
	restarted(t, s, "file of another package", put(map[string]string{"mail/greeting.txt": "hi"}),
		`embedded file changed: mail.greeting\.txt`, "v1 conf/.env=3;web/a.txt=1;web/sub/b.txt=two; hi")
	restarted(t, s, "one of thousands", put(map[string]string{"web/many/7/7.txt": "x"}),
		`embedded file changed: web.many.7.7\.txt`, "v1 conf/.env=3;web/a.txt=1;web/sub/b.txt=two; hi")
	restarted(t, s, "file added", put(map[string]string{"web/new/c.txt": "4"}),
		`embedded file added: web.new.c\.txt`, "v1 conf/.env=3;web/a.txt=1;web/new/c.txt=4;web/sub/b.txt=two; hi")
	restarted(t, s, "file removed", remove("web/sub/b.txt"),
		`embedded file removed: web.sub.b\.txt`, "v1 conf/.env=3;web/a.txt=1;web/new/c.txt=4; hi")
	restarted(t, s, "file with a dot under all:", put(map[string]string{"conf/.env": "5"}),
		`embedded file changed: conf.\.env`, "v1 conf/.env=5;web/a.txt=1;web/new/c.txt=4; hi")

	quiet("files that are not embedded", put(map[string]string{"notes.txt": "x", "web/.x": "x", "web/_x/y.txt": "x", "web/a.txt~": "x", "conf/.env.swp": "x"}))
	quiet("temporary file", func() { put(map[string]string{"web/a.txt.tmp": "x"})(); remove("web/a.txt.tmp")() })
	save(t, s, map[string]string{"web/a.txt": "1"})
	if v, detail := s.Verdict(); v != NoChange {
		t.Errorf("the same contents: %s %s", v, detail)
	}

	step(t, s, "Go code only", map[string]string{"main.go": embedServer(`"v2"`)}, Patched, "v2 conf/.env=5;web/a.txt=1;web/new/c.txt=4; hi")
	// go build embeds these two.
	quiet("editors' files removed", remove("web/a.txt~", "conf/.env.swp"))
	restarted(t, s, "Go code too", put(map[string]string{"main.go": embedServer(`"v3"`), "web/a.txt": "one"}),
		`embedded file changed: web.a\.txt`, "v3 conf/.env=5;web/a.txt=one;web/new/c.txt=4; hi")

	// A restart that would not build does not happen.
	const v3 = "v3 conf/.env=5;web/a.txt=one;web/new/c.txt=4; hi"
	step(t, s, "Go code that does not compile", map[string]string{"main.go": embedServer("missing"), "web/a.txt": "uno"}, Refused, v3)
	for ok := true; ok; { // hgo may notice the other file later, and show the error again
		_, ok = s.Wait(verdictLine, 2*time.Second)
	}
	restarted(t, s, "fixed", put(map[string]string{"main.go": embedServer(`"v4"`)}),
		`embedded file changed: web.a\.txt`, "v4 conf/.env=5;web/a.txt=uno;web/new/c.txt=4; hi")
	remove("mail/greeting.txt")()
	if v, detail := s.Verdict(); v != Refused {
		t.Errorf("the only file of a pattern removed: %s %s", v, detail)
	}
	if _, ok := s.Wait(regexp.MustCompile("pattern greeting.txt: no matching files found"), 5*time.Second); !ok {
		t.Error("the only file of a pattern removed: hgo did not say what is missing")
	}
	restarted(t, s, "and written again", put(map[string]string{"mail/greeting.txt": "salut"}),
		`embedded file changed: mail.greeting\.txt`, "v4 conf/.env=5;web/a.txt=uno;web/new/c.txt=4; salut")
}

// TestEmbedDuringBuild saves embedded files while the program is built.
func TestEmbedDuringBuild(t *testing.T) {
	s := startOne(t, map[string]string{
		"main.go":           embedServer(`"v1"`),
		"web/a.txt":         "1",
		"conf/x":            "2",
		"mail/mail.go":      "package mail\n\nimport _ \"embed\"\n\n//go:embed greeting.txt\nvar Greeting string\n",
		"mail/greeting.txt": "hello",
	})
	building := regexp.MustCompile("^hgo › building")
	save(t, s, map[string]string{"web/a.txt": "2"})
	if _, ok := s.Wait(building, time.Minute); !ok {
		t.Fatalf("no restart:\n%s", s.Log())
	}
	time.Sleep(200 * time.Millisecond)
	save(t, s, map[string]string{"web/a.txt": "3", "web/b.txt": "4"})
	if _, ok := s.Wait(watchingLine, 2*time.Minute); !ok {
		t.Fatalf("the program did not come back:\n%s", s.Log())
	}
	s.waitServing()
	if got := s.Body("/"); got != "v1 conf/x=2;web/a.txt=3;web/b.txt=4; hello\n" {
		t.Errorf("saved during a build: the page is %q", got)
	}

	// The build fails without the file, and is tried again when it is back.
	save(t, s, map[string]string{"mail/greeting.txt": "hi"})
	if _, ok := s.Wait(building, time.Minute); !ok {
		t.Fatalf("no restart:\n%s", s.Log())
	}
	if err := os.Remove(filepath.Join(s.dir, "mail/greeting.txt")); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Wait(regexp.MustCompile("waiting for the next save"), 2*time.Minute); !ok {
		t.Fatalf("the build did not fail:\n%s", s.Log())
	}
	save(t, s, map[string]string{"mail/greeting.txt": "hey"})
	if _, ok := s.Wait(watchingLine, 2*time.Minute); !ok {
		t.Fatalf("the program did not come back:\n%s", s.Log())
	}
	s.waitServing()
	if got := s.Body("/"); got != "v1 conf/x=2;web/a.txt=3;web/b.txt=4; hey\n" {
		t.Errorf("after a build that failed: the page is %q", got)
	}
}

// TestEmbedOwn: a program that writes to a file that it embeds while it starts
// is built once for each save. hgo would not get to the end of that otherwise.
func TestEmbedOwn(t *testing.T) {
	prog := func(value, data string) map[string]string {
		return map[string]string{"main.go": serve("\t_ \"embed\"\n\n\t_ \"example.com/app/early\"", value+`, log != ""`, `
//go:embed log.txt
var log string

func init() { _ = os.WriteFile("log.txt", `+data+`, 0o600) }
`)}
	}
	files := prog(`"v1"`, "fmt.Append(nil, os.Getpid())")
	files["log.txt"] = ""
	files["early/early.go"] = "package early\n\nfunc init() {}\n"
	s := startOne(t, files)
	builds := func(want int) {
		t.Helper()
		time.Sleep(500 * time.Millisecond) // for hgo to look again
		if n := strings.Count(s.Log(), "hgo › building"); n != want {
			t.Fatalf("%d builds, want %d:\n%s", n, want, s.Log())
		}
	}
	const note = "hgo ! changed while the program started, which does not count as a save: log.txt"
	builds(1)
	if !strings.Contains(s.Log(), note) {
		t.Errorf("no word about it:\n%s", s.Log())
	}
	step(t, s, "a patch", prog(`"v2"`, "fmt.Append(nil, os.Getpid())"), Patched, "v2 false")
	restarted(t, s, "a save of the file", func() { save(t, s, map[string]string{"log.txt": "mine"}) }, `embedded file changed: log\.txt`, "v2 true")
	builds(2)
	step(t, s, "now the same contents each time", prog(`"v2"`, `[]byte("same")`), Restart, "v2 true")
	builds(3)

	// It ends before its agent starts.
	save(t, s, map[string]string{"early/early.go": "package early\n\nimport \"os\"\n\nfunc init() {\n\t_ = os.WriteFile(\"log.txt\", []byte(\"early\"), 0o600)\n\tos.Exit(3)\n}\n"})
	if _, ok := s.Wait(regexp.MustCompile("^hgo · waiting for the next save"), time.Minute); !ok {
		t.Fatalf("the program did not end:\n%s", s.Log())
	}
	builds(4)
}

// TestEmbedOwnLate: as TestEmbedOwn, for a program that takes longer to start
// than hgo to compile its packages. At the end it crashes right after its agent
// has started.
func TestEmbedOwnLate(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("\t_ \"embed\"\n\n\t_ \"example.com/app/early\"", value+`, log != ""`, "//go:embed log.txt\nvar log string\n"+decls)}
	}
	files := prog(`"v1"`, "")
	files["log.txt"] = ""
	files["early/early.go"] = "package early\n\nimport (\n\t\"os\"\n\t\"time\"\n)\n\nfunc init() {\n\ttime.Sleep(2 * time.Second)\n\t_ = os.WriteFile(\"log.txt\", []byte(\"early\"), 0o600)\n}\n"
	s := startOne(t, files)
	step(t, s, "a patch", prog(`"v2"`, ""), Patched, "v2 false")
	save(t, s, prog(`"v3"`, "var state struct{ A int }\n\nfunc init() { go panic(\"at once\") }\n"))
	if code := s.ends(t); code != 2 {
		t.Errorf("exit code %d, want 2", code)
	}
	if log := s.Log(); !strings.Contains(log, "hgo ✗ program exited: exit status 2") {
		t.Errorf("hgo's messages:\n%s", log)
	}
}

// TestEmbedNewPackage: what a package embeds that the program gets by a patch
// is watched, also a file that is written after the code that asks for it.
func TestEmbedNewPackage(t *testing.T) {
	s := startOne(t, map[string]string{"main.go": serve("", `"none"`, "")})
	step(t, s, "import it, without its file", map[string]string{
		"tmpl/tmpl.go": "package tmpl\n\nimport _ \"embed\"\n\n//go:embed html/page.html\nvar page string\n\nfunc Page() string { return page }\n",
		"main.go":      serve("\t\"example.com/app/tmpl\"", "tmpl.Page()", ""),
	}, Refused, "none")
	step(t, s, "the file", map[string]string{"tmpl/html/page.html": "one"}, Patched, "one")
	restarted(t, s, "edit it", func() { save(t, s, map[string]string{"tmpl/html/page.html": "two"}) },
		`embedded file changed: tmpl.html.page\.html`, "two")
	step(t, s, "embed another", map[string]string{"tmpl/html/more.html": "+more",
		"main.go": serve("\t_ \"embed\"\n\n\t\"example.com/app/tmpl\"", "tmpl.Page()+more", "//go:embed tmpl/html/more.html\nvar more string\n")}, Patched, "two+more")
	restarted(t, s, "edit that", func() { save(t, s, map[string]string{"tmpl/html/more.html": "+much more"}) },
		`embedded file changed: tmpl.html.more\.html`, "two+much more")
}

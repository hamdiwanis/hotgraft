//go:build e2e

package e2e

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft"
)

// waitFor waits until ok returns true.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still not: %s", what)
		}
	}
}

// waitPage waits until the page is page: what a patch starts may take longer
// than the patch.
func waitPage(t *testing.T, s *Session, page string) {
	t.Helper()
	got := ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = strings.TrimSuffix(s.Body("/"), "\n"); got == page {
			return
		}
	}
	t.Fatalf("the page is %q, want %q", got, page)
}

func mustPatch(t *testing.T, s *Session, files map[string]string) {
	t.Helper()
	save(t, s, files)
	if v, detail := s.Verdict(); v != Patched {
		t.Fatalf("%s %s, want patched", v, detail)
	}
}

// hookMain is the command that TestOnPatch gives to -on-patch. It adds what
// hgo tells it to the file runs in the folder in its first argument. While
// there is a file hold, it stays and lets the file alive grow.
const hookMain = `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func add(name, text string) {
	f, err := os.OpenFile(filepath.Join(os.Args[1], name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprint(f, text)
	f.Close()
}

func exists(name string) bool { _, err := os.Stat(filepath.Join(os.Args[1], name)); return err == nil }

func main() {
	what := strings.ReplaceAll(os.Getenv("HOTGRAFT_FUNCS"), "\n", "|")
	if vars := os.Getenv("HOTGRAFT_VARS"); vars != "" {
		what += " set " + strings.ReplaceAll(vars, "\n", "|")
	}
	add("runs", os.Getenv("HOTGRAFT_EVENT")+" "+os.Getenv("HOTGRAFT_PID")+" "+what+"\n")
	for exists("hold") {
		add("alive", ".")
		time.Sleep(5 * time.Millisecond)
	}
	if exists("fail") {
		os.Exit(3)
	}
}
`

// TestOnPatch gives hgo a command to run after each save that is live.
func TestOnPatch(t *testing.T) {
	// The space in the path tests how hgo passes the command to the shell.
	hook := filepath.Join(t.TempDir(), "my hook")
	writeFiles(t, hook, map[string]string{"go.mod": "module example.com/hook\n\ngo 1.25\n", "main.go": hookMain})
	if err := run(hook, goBin(), "build", "-o", "hook"+exe, "."); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string { return filepath.Join(hook, name) }
	touch := func(name string) { writeFiles(t, hook, map[string]string{name: ""}) }
	want := ""
	check := func(name string) {
		t.Helper()
		got := ""
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && len(got) < len(want); time.Sleep(20 * time.Millisecond) {
			b, _ := os.ReadFile(file("runs"))
			got = string(b)
		}
		if got != want {
			t.Fatalf("%s: runs of the command:\n%swant:\n%s", name, got, want)
		}
	}

	dir := t.TempDir()
	prog := func(value, decls string) string {
		return serve("\tlib \"example.com/app/lib.v1\"", "os.Getpid(), "+value+", lib.Name()", decls)
	}
	lib := func(name string) string {
		return "package lib\n\nfunc Name() string { return \"" + name + "\" }\n"
	}
	writeFiles(t, dir, map[string]string{
		"go.mod":        "module example.com/app\n\ngo 1.25\n",
		"main.go":       prog(`"a1"`, "type T struct{ A int }\n\nvar t T\n"),
		"lib.v1/lib.go": lib("b1"),
	})
	addr := freeAddr(t)
	// The echo keeps the shell in between: hgo has to end both.
	s := StartFlags(t, dir, ".", addr, []string{"-on-patch", `"` + file("hook"+exe) + `" "` + hook + `" && echo hook done`}, addr)
	pid := func() string { p, _, _ := strings.Cut(s.Body("/"), " "); return p }
	first := pid()

	// One run for a save of two packages, and none for the start.
	mustPatch(t, s, map[string]string{"main.go": prog(`"a2"`, "type T struct{ A int }\n\nvar t T\n"), "lib.v1/lib.go": lib("b2")})
	want = "patched " + first + " example.com/app/lib.v1.Name|main.handler\n"
	check("two packages")
	if _, ok := s.Wait(regexp.MustCompile(`^hook done`), 20*time.Second); !ok {
		t.Error("the command's output is missing")
	}
	save(t, s, map[string]string{"lib.v1/lib.go": lib("b2") + "\n// A comment.\n"})
	if v, detail := s.Verdict(); v != NoChange {
		t.Fatalf("a comment: %s %s", v, detail)
	}

	// Patches go on while it runs, and get one more run together.
	touch("hold")
	mustPatch(t, s, map[string]string{"lib.v1/lib.go": lib("b3")})
	want += "patched " + first + " example.com/app/lib.v1.Name\n"
	check("after a save that changed nothing")
	for i := range 3 {
		v := fmt.Sprint("b4.", i)
		mustPatch(t, s, map[string]string{"lib.v1/lib.go": lib(v)})
		if got := s.Body("/"); got != first+" a2 "+v+"\n" {
			t.Errorf("a patch while the command runs: %q", got)
		}
	}
	mustPatch(t, s, map[string]string{"main.go": prog(`"a3"`, "type T struct{ A int }\n\nvar t T\n")})
	check("while it runs")
	if err := os.Remove(file("hold")); err != nil {
		t.Fatal(err)
	}
	want += "patched " + first + " example.com/app/lib.v1.Name|main.handler\n"
	check("several patches while it ran")

	// A variable gets a new initial value, alone and with a function.
	mustPatch(t, s, map[string]string{"main.go": prog(`"a3", t.A`, "type T struct{ A int }\n\nvar t T\n")})
	want += "patched " + first + " main.handler\n"
	check("before the variable changes")
	mustPatch(t, s, map[string]string{"main.go": prog(`"a3", t.A`, "type T struct{ A int }\n\nvar t = T{5}\n")})
	want += "patched " + first + "  set main.t\n"
	check("a variable")
	mustPatch(t, s, map[string]string{"main.go": prog(`"a3", -t.A`, "type T struct{ A int }\n\nvar t = T{6}\n")})
	want += "patched " + first + " main.handler set main.t\n"
	check("a variable and a function")

	// One that fails ends nothing.
	touch("fail")
	mustPatch(t, s, map[string]string{"lib.v1/lib.go": lib("b5")})
	want += "patched " + first + " example.com/app/lib.v1.Name\n"
	check("failing")
	if _, ok := s.Wait(regexp.MustCompile(`^hgo ! -on-patch: exit status 3$`), 20*time.Second); !ok {
		t.Error("hgo did not say that the command failed")
	}
	if err := os.Remove(file("fail")); err != nil {
		t.Fatal(err)
	}

	// A restart makes the save live too.
	save(t, s, map[string]string{"main.go": prog(`"a4"`, "type T struct{ A, B int }\n\nvar t T\n")})
	if v, detail := s.Verdict(); v != Restart {
		t.Fatalf("a changed type: %s %s", v, detail)
	}
	want += "restarted " + pid() + " \n"
	check("restart")

	// It does not outlive hgo.
	alive := func() int64 {
		if fi, err := os.Stat(file("alive")); err == nil {
			return fi.Size()
		}
		return 0
	}
	before := alive()
	touch("hold")
	mustPatch(t, s, map[string]string{"lib.v1/lib.go": lib("b6")})
	waitFor(t, "the command runs", func() bool { return alive() > before })
	s.stop()
	size := alive()
	time.Sleep(200 * time.Millisecond)
	if now := alive(); now != size {
		_ = os.Remove(file("hold"))
		t.Error("the command still runs after hgo ended")
	}
}

// event is a line that hgo run -json writes.
type event struct {
	Version  int
	Time     time.Time
	Event    string
	Package  string
	Dir      string
	PID      int
	Packages int

	Functions    []string
	Variables    []string
	Files        []string
	DurationMS   float64  `json:"duration_ms"`
	KeptClosures []string `json:"kept_closures"`
	StartupOnly  []string `json:"startup_only"`
	Reasons      []string
	Message      string
	Signal       string
	Code         *int
	Errors       []struct {
		File         string
		Line, Column int
		Message      string
	}
}

func parseEvent(t *testing.T, line string) event {
	t.Helper()
	var e event
	if err := json.Unmarshal([]byte(line), &e); err != nil || e.Version != 1 || e.Time.IsZero() || e.Event == "" || e.Event == "fake" {
		t.Fatalf("not an event of hgo (%v): %s", err, line)
	}
	return e
}

// nextEvent reads the next event, which has to be want.
func nextEvent(t *testing.T, s *Session, want string) event {
	t.Helper()
	select {
	case l, ok := <-s.events:
		if !ok {
			t.Fatalf("no more events, want %s:\n%s", want, s.Log())
		}
		e := parseEvent(t, l)
		if e.Event != want {
			t.Fatalf("want %s, got %s", want, l)
		}
		return e
	case <-time.After(time.Minute):
		t.Fatalf("no event, want %s:\n%s", want, s.Log())
	}
	panic("unreachable")
}

// TestJSON reads the events of a program that prints things like them, and
// halves of lines, to its standard output.
func TestJSON(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("", "os.Getpid(), "+value, `
var made = func() []func() string {
	fmt.Print("{\"version\":1,\"event\":\"fake\"}\nhalf a line")
	fmt.Fprintln(os.Stderr) // the harness reads hgo's messages from there
	a, b := "a", "b"
	_ = b
	return []func() string{func() string { return a }}
}()
`+decls)}
	}
	const add = "\nfunc add(a, b string) { made = append(made, func() string { return %s }) }\n\nfunc init() { add(\"a\", \"b\") }\n"
	start := func(t *testing.T) *Session {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n"})
		writeFiles(t, dir, prog(`"v1"`, fmt.Sprintf(add, "a")))
		addr := freeAddr(t)
		return StartFlags(t, dir, ".", addr, []string{"-json"}, addr)
	}

	t.Run("events", func(t *testing.T) {
		s := start(t)
		next := func(want string) event {
			t.Helper()
			return nextEvent(t, s, want)
		}
		same := func(a, b string) bool { // links and short names of the temp folder aside
			fa, errA := os.Stat(a)
			fb, errB := os.Stat(b)
			return errA == nil && errB == nil && os.SameFile(fa, fb)
		}
		pid := func() int { p, _, _ := strings.Cut(s.Body("/"), " "); n, _ := strconv.Atoi(p); return n }

		if e := next("building"); e.Package != "." || !same(e.Dir, s.dir) {
			t.Errorf("building %q in %q", e.Package, e.Dir)
		}
		first := pid()
		if e := next("watching"); e.PID != first || e.Packages != 1 || !same(e.Dir, s.dir) {
			t.Errorf("watching: %+v, want pid %d", e, first)
		}
		step(t, s, "patch", prog(`"v2"`, fmt.Sprintf(add, "a")), Patched, fmt.Sprint(first, " v2"))
		if e := next("patched"); !slices.Equal(e.Functions, []string{"main.handler"}) || e.Variables == nil || len(e.Variables) > 0 || e.DurationMS <= 0 || e.KeptClosures == nil || len(e.KeptClosures) > 0 {
			t.Errorf("patched: %+v", e)
		}
		step(t, s, "a new variable", prog(`"v2", limit`, fmt.Sprintf(add, "a")+"\nvar limit = 1\n"), Patched, fmt.Sprint(first, " v2 1"))
		next("patched")
		step(t, s, "its value", prog(`"v2", limit`, fmt.Sprintf(add, "a")+"\nvar limit = 2\n"), Patched, fmt.Sprint(first, " v2 2"))
		if e := next("patched"); e.Functions == nil || len(e.Functions) > 0 || !slices.Equal(e.Variables, []string{"main.limit"}) {
			t.Errorf("patched a variable: %+v", e)
		}
		step(t, s, "without it", prog(`"v2"`, fmt.Sprintf(add, "a")), Patched, fmt.Sprint(first, " v2"))
		next("patched")
		step(t, s, "another captured variable", prog(`"v2"`, fmt.Sprintf(add, "b")), Patched, fmt.Sprint(first, " v2"))
		if e := next("patched"); !slices.Contains(e.Functions, "main.add") || !slices.Equal(e.KeptClosures, []string{"main.add"}) {
			t.Errorf("patched, keeping a closure: %+v", e)
		}
		step(t, s, "comment", prog(`"v2"`, fmt.Sprintf(add, "b")+"\n// A comment.\n"), NoChange, fmt.Sprint(first, " v2"))
		next("unchanged")
		step(t, s, "compile error", prog(`missing, 1+"v2"`, fmt.Sprintf(add, "b")), Refused, fmt.Sprint(first, " v2"))
		if e := next("compile_error"); len(e.Errors) != 2 || !same(e.Errors[0].File, filepath.Join(s.dir, "main.go")) || e.Errors[0].Line != 10 ||
			e.Errors[0].Column != 31 || e.Errors[0].Message != "undefined: missing" || !strings.Contains(e.Message, "main.go:10:31: undefined: missing") {
			t.Errorf("compile error: %+v", e)
		}
		save(t, s, prog(`"v3"`, fmt.Sprintf(add, "b")+"\nfunc init() {\n\tif len(os.Args) > 5 {\n\t\tpanic(1)\n\t}\n}\n"))
		if v, detail := s.Verdict(); v != Restart {
			t.Fatalf("an init function: %s %s", v, detail)
		}
		if e := next("restarting"); !slices.Equal(e.Reasons, []string{"initialization changed: main.init.1"}) {
			t.Errorf("restarting: %q", e.Reasons)
		}
		next("building")
		if e := next("watching"); e.PID == first || e.PID != pid() {
			t.Errorf("after the restart: pid %d, want %d", e.PID, pid())
		}
		if log := s.Log(); !strings.Contains(log, "half a line") || !strings.Contains(log, "hgo ✓ patched main.handler · ") {
			t.Errorf("standard error lacks what the program or hgo printed:\n%s", log)
		}
		mustPatch(t, s, prog("func() string { os.Exit(4); return \"\" }()", fmt.Sprintf(add, "b")+"\nfunc init() {\n\tif len(os.Args) > 5 {\n\t\tpanic(1)\n\t}\n}\n"))
		next("patched")
		s.Body("/")
		if e := next("exited"); e.Code == nil || *e.Code != 4 {
			t.Errorf("exited: %+v, want code 4", e)
		}
		if l, ok := <-s.events; ok {
			t.Errorf("after the last event: %s", l)
		}
	})

	t.Run("nobody reads", func(t *testing.T) {
		s := start(t)
		if err := s.stdout.Close(); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" { // notices only when it writes an event
			save(t, s, prog(`"v2"`, fmt.Sprintf(add, "a")))
		}
		for deadline := time.After(20 * time.Second); ; {
			select {
			case _, ok := <-s.lines:
				if ok {
					continue
				}
			case <-deadline:
				t.Fatal("hgo still runs")
			}
			break
		}
		if status, _, body := s.Get("/"); status != 0 {
			t.Errorf("the program still runs: %q", body)
		}
	})

	t.Run("first build fails", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": "package main\n\nimport \"example.com/app/sub\"\n\nfunc main() { sub.F() }\n",
			"sub/sub.go": "package sub\n\nfunc F() {\n\treturn missing\n}\n"})
		c := exec.Command(hgo(t), "run", "-go", goBin(), "-json", ".")
		c.Dir, c.Env = dir, env()
		out, err := c.Output()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Errorf("hgo: %v, want exit status 1", err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 2 || parseEvent(t, lines[0]).Event != "building" {
			t.Fatalf("events:\n%s", out)
		}
		e := parseEvent(t, lines[1])
		if e.Event != "compile_error" || len(e.Errors) == 0 || filepath.Base(e.Errors[0].File) != "sub.go" || e.Errors[0].Line != 4 || !strings.Contains(e.Message, "undefined: missing") {
			t.Errorf("event: %s", lines[1])
		}
		if _, err := os.Stat(e.Errors[0].File); err != nil {
			t.Errorf("the file of the error: %v", err)
		}
	})
}

// moduleProxy makes a module proxy that has this version of hotgraft, points
// the go command at it, and returns the version.
func moduleProxy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	version := writeProxy(t, dir, hotgraft.Source, ".")
	url := filepath.ToSlash(dir)
	if !strings.HasPrefix(url, "/") {
		url = "/" + url // C:/...
	}
	for k, v := range map[string]string{"GOPROXY": "file://" + url, "GOSUMDB": "off", "GOMODCACHE": t.TempDir(), "GOFLAGS": "-modcacherw"} {
		t.Setenv(k, v)
	}
	return version
}

// writeProxy writes a module proxy to dir that has the files and folders of
// src as the only version of hotgraft, and returns the version.
func writeProxy(t *testing.T, dir string, src fs.FS, paths ...string) string {
	t.Helper()
	const module, version = "github.com/hamdiwanis/hotgraft", "v0.99.0"
	mod, err := fs.ReadFile(src, "go.mod")
	if err != nil {
		t.Fatal(err)
	}
	at := module + "/@v/" + version
	writeFiles(t, dir, map[string]string{at + ".mod": string(mod), at + ".info": `{"Version":"` + version + `"}`, module + "/@v/list": version + "\n"})
	f, err := os.Create(filepath.Join(dir, filepath.FromSlash(at+".zip")))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	add := func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// The go command leaves out other modules, and refuses a zip file
			// that has one.
			if _, err := fs.Stat(src, p+"/go.mod"); err == nil {
				return fs.SkipDir
			}
			return nil
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		w, err := z.Create(module + "@" + version + "/" + p)
		if err == nil {
			_, err = w.Write(data)
		}
		return err
	}
	for _, p := range paths {
		err = errors.Join(err, fs.WalkDir(src, p, add))
	}
	if err := errors.Join(err, z.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return version
}

// TestReload runs programs that import package reload, and so require the
// module that hgo adds to a program itself.
func TestReload(t *testing.T) {
	version := moduleProxy(t)
	checkout := filepath.ToSlash(root)
	const module = "github.com/hamdiwanis/hotgraft"
	const imports = "\t\"sync/atomic\"\n\n\t\"" + module + "/reload\""
	prog := func(render, again string) map[string]string {
		return map[string]string{"main.go": serve(imports, "page.Load()", `
var page atomic.Value

func render() string { return "`+render+`" }

func again(p reload.Patch) { `+again+` }

func init() {
	page.Store(render())
	reload.OnPatch(again)
}
`)}
	}
	const store = "page.Store(fmt.Sprint(render(), p.Funcs))"
	const goMod = "module example.com/app\n\ngo 1.25\n\nrequire " + module + " "
	required, replaced := goMod+version+"\n", goMod+"v0.0.0\n\nreplace "+module+" => "+checkout+"\n"

	t.Run("callback", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"go.mod": required})
		writeFiles(t, dir, prog("v1", store))
		if err := run(dir, goBin(), "mod", "tidy"); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
		addr := freeAddr(t)
		s := Start(t, dir, ".", addr, addr)
		waitPage(t, s, "v1") // not called for the start
		mustPatch(t, s, prog("v2", store))
		waitPage(t, s, "v2[main.render]")
		// The callback itself, and something else in the same save.
		mustPatch(t, s, prog("v3", `page.Store(fmt.Sprint("new ", render(), p.Funcs))`))
		waitPage(t, s, "new v3[main.again main.render]")
		mustPatch(t, s, prog("v4", `panic("a mistake")`))
		waitFor(t, "the panic is reported", func() bool {
			return strings.Contains(s.Log(), "\nhotgraft: a function registered with reload.OnPatch panicked: a mistake\n")
		})
		mustPatch(t, s, prog("v5", store))
		waitPage(t, s, "v5[main.again main.render]")
		// A package that is new to the program: its init is all that runs.
		files := prog("v5", store)
		files["main.go"] = strings.Replace(files["main.go"], "/reload\"", "/reload\"\n\t_ \"example.com/app/plug\"", 1)
		files["plug/plug.go"] = "package plug\n\nvar done bool\n\nfunc init() { done = true }\n"
		save(t, s, files)
		if v, detail := s.Verdict(); v != Patched {
			t.Fatalf("import _: %s %s", v, detail)
		}
		waitPage(t, s, "v5[example.com/app/plug.init]")
		if after, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(after) != string(before) {
			t.Errorf("go.mod was changed:\n%s", after)
		}
		if strings.Contains(s.Log(), "restarting") || !strings.Contains(s.Log(), "watching . · 1 package ·") {
			t.Errorf("hgo restarted, or watches more than the program:\n%s", s.Log())
		}
	})

	// The program has the package because of the agent only, until a patch
	// uses it.
	t.Run("registered by a patch", func(t *testing.T) {
		dir := t.TempDir()
		old := map[string]string{"main.go": serve("\t\"sync/atomic\"", "page()", `
var cached atomic.Value

func render() string { return "v1" }

func init() { cached.Store(render()) }

func page() any { return cached.Load() }
`)}
		with := func(render string) map[string]string {
			return map[string]string{"main.go": serve("\t\"sync\"\n"+imports, "page()", `
var cached atomic.Value

func render() string { return "`+render+`" }

func init() { cached.Store(render()) }

var once sync.Once

func page() any {
	once.Do(func() {
		reload.OnPatch(func(p reload.Patch) { cached.Store(fmt.Sprint(render(), p.Funcs)) })
	})
	return cached.Load()
}
`)}
		}
		writeFiles(t, dir, map[string]string{"go.mod": replaced})
		writeFiles(t, dir, old)
		addr := freeAddr(t)
		s := Start(t, dir, ".", addr, addr)
		mustPatch(t, s, with("v2"))
		waitPage(t, s, "v1") // registers it
		mustPatch(t, s, with("v3"))
		waitPage(t, s, "v3[main.render]")
	})

	for _, tc := range []struct {
		name   string
		files  map[string]string // besides the program in app
		vendor []string          // go command that makes the vendor folder
	}{
		{"vendored", map[string]string{"app/go.mod": required}, []string{"mod", "vendor"}},
		{"vendored and replaced", map[string]string{"app/go.mod": replaced}, []string{"mod", "vendor"}},
		{"checkout in the workspace", map[string]string{"app/go.mod": required, "go.work": "go 1.25\n\nuse (\n\t./app\n\t" + checkout + "\n)\n"}, nil},
		{"replaced by the workspace", map[string]string{"app/go.mod": required, "go.work": "go 1.25\n\nuse ./app\n\nreplace " + module + " => " + checkout + "\n"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			app := filepath.Join(root, "app")
			writeFiles(t, root, tc.files)
			writeFiles(t, app, prog("v1", store))
			if tc.files["go.work"] == "" {
				if err := run(app, goBin(), "mod", "tidy"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.vendor != nil {
				if err := run(app, goBin(), tc.vendor...); err != nil {
					t.Fatal(err)
				}
			}
			addr := freeAddr(t)
			s := Start(t, app, ".", addr, addr)
			mustPatch(t, s, prog("v2", store))
			waitPage(t, s, "v2[main.render]")
			if !strings.Contains(s.Log(), "watching . · 1 package ·") {
				t.Errorf("hgo watches more than the program:\n%s", s.Log())
			}
		})
	}
}

// TestJSONEmbed: the reason for a restart that is not about code is in the
// events too, and a save of the same contents is one without a change.
func TestJSONEmbed(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":    "module example.com/app\n\ngo 1.25\n",
		"main.go":   embedServer(`"v1"`),
		"web/a.txt": "1", "conf/.env": "3",
		"mail/mail.go":      "package mail\n\nimport _ \"embed\"\n\n//go:embed greeting.txt\nvar Greeting string\n",
		"mail/greeting.txt": "hello",
	})
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-json"}, addr)
	next := func(want string) event {
		t.Helper()
		for {
			select {
			case l, ok := <-s.events:
				if !ok {
					t.Fatalf("no more events, want %s", want)
				}
				if e := parseEvent(t, l); e.Event == want {
					return e
				}
			case <-time.After(time.Minute):
				t.Fatalf("no event, want %s", want)
			}
		}
	}
	next("watching")
	writeFiles(t, dir, map[string]string{"web/a.txt": "1"})
	next("unchanged")
	writeFiles(t, dir, map[string]string{"web/a.txt": "2"})
	if e := next("restarting"); len(e.Reasons) != 1 || e.Reasons[0] != filepath.FromSlash("embedded file changed: web/a.txt") {
		t.Errorf("restarting because of %q", e.Reasons)
	}
	next("watching")
}

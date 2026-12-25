package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIsTest(t *testing.T) {
	for name, want := range map[string]bool{"Test": true, "TestA": true, "Test_a": true, "Test1": true, "TestÄ": true, "Testing": false, "Testä": false, "test": false, "XTest": false} {
		if got := isTest(name, "Test"); got != want {
			t.Errorf("isTest(%q) = %v", name, got)
		}
	}
}

func TestRenameMain(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"func main() { main() }", "func hgoMain() { hgoMain() }"},
		{"func Test() { go main(); f := main; _ = f }", "func Test() { go hgoMain(); f := hgoMain; _ = f }"},
		{"func f() { main := 1; _ = main; _ = T{main: main}; x.main() }", "func f() { main := 1; _ = main; _ = T{main: main}; x.main() }"},
		{"func (t T) main() {}", "func (t T) main() {}"},
		{"type T struct{ main int }; var _ = \"main\" // main", "type T struct{ main int }; var _ = \"main\" // main"},
	} {
		src := "package main\n" + tc.src + "\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(renameMain(f, fset, []byte(src))); got != "package main\n"+tc.want+"\n" {
			t.Errorf("%s:\ngot %s", tc.src, got)
		}
	}
}

// testFolder makes the testPackage of a module with files.
func testFolder(t *testing.T, files map[string]string) *testPackage {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = "module example.com/app\n\ngo 1.25\n"
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := findTestPackage("go", dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGenerate(t *testing.T) {
	p := testFolder(t, map[string]string{
		"a.go":              "package app\n",
		"b_test.go":         "//go:debug panicnil=1\npackage app\n\nimport \"testing\"\n\nfunc TestB(*testing.T) {}\nfunc Testify() {}\nfunc BenchmarkB(*testing.B) {}\nfunc FuzzB(*testing.F) {}\nfunc (T) TestNot() {}\n",
		"a_test.go":         "package app_test\n\nfunc TestA(*testing.T) {}\nfunc TestMain(m *testing.M) {}\nfunc ExampleB() {\n\t// Output: b\n}\nfunc ExampleA() {\n\t// Unordered output: a\n}\nfunc ExampleNone() {}\n",
		"c_windows_test.go": "package app\n\nfunc TestWindows(*testing.T) {}\n",
		"d_plan9_test.go":   "package app\n\nfunc TestPlan9(*testing.T) {}\n",
		"_e_test.go":        "package app\n\nfunc TestE(*testing.T) {}\n",
	})
	p.ctx.GOOS = "linux"
	if changed, err := p.generate(); err != nil || !changed {
		t.Fatal(changed, err)
	}
	var got []string
	for to := range p.replace {
		if rel, err := filepath.Rel(p.dir, to); err == nil && filepath.IsLocal(rel) {
			got = append(got, filepath.ToSlash(rel))
		}
	}
	slices.Sort(got)
	want := []string{"app.test/zzzhgo.main.go", "app_test/zzzhgo.go", "app_test/zzzhgoa.go", "zzzhgob.go"}
	if !slices.Equal(got, want) {
		t.Errorf("overlay has %q, want %q", got, want)
	}
	if data, _ := os.ReadFile(p.replace[filepath.Join(p.dir, "zzzhgob.go")]); !bytes.HasPrefix(data, []byte("//line "+filepath.ToSlash(p.dir)+"/b_test.go:1:1\n//go:debug")) {
		t.Errorf("copy of b_test.go: %s", data)
	}
	main, err := os.ReadFile(p.replace[filepath.Join(p.mainDir, "zzzhgo.main.go")])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"//go:debug panicnil=1\n", "_test \"example.com/app\"\n", "_xtest \"example.com/app/app_test\"\n",
		"test := []testing.InternalTest{\n\t\t{\"TestB\", _test.TestB},\n\t\t{\"TestA\", _xtest.TestA},\n\t}\n",
		"{\"BenchmarkB\", _test.BenchmarkB},", "{\"FuzzB\", _test.FuzzB},",
		"{\"ExampleB\", _xtest.ExampleB, \"b\\n\", false},\n\t\t{\"ExampleA\", _xtest.ExampleA, \"a\\n\", true},\n\t}",
		"_xtest.TestMain(m)\n\tos.Exit(testing.HgoCode(m))\n",
		"testing.HgoStart(\"example.com/app\", \"example.com/app\", hgoLists, hgoagent.RunTests)\n",
	} {
		if !strings.Contains(string(main), want) {
			t.Errorf("no %q in\n%s", want, main)
		}
	}

	// The same files make the same overlay.
	before := maps.Clone(p.replace)
	if changed, err := p.generate(); err != nil || changed || !maps.Equal(before, p.replace) {
		t.Errorf("again: %v %v", changed, err)
	}
	// Later, no tests are none to run.
	for _, f := range []string{"a_test.go", "b_test.go"} {
		if err := os.Remove(filepath.Join(p.dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := p.generate(); err != nil || !changed || p.replace[filepath.Join(p.dir, "app_test", "zzzhgo.go")] == "" {
		t.Errorf("without test files: %v %v", changed, err)
	}
	if _, err := testFolder(t, map[string]string{"a.go": "package app\n"}).generate(); !errors.Is(err, errNoTests) {
		t.Errorf("no test files at first: %v", err)
	}
}

func TestGenerateMain(t *testing.T) {
	p := testFolder(t, map[string]string{
		"main.go":   "package main\n\nfunc main() {}\n",
		"more.go":   "package main\n\nfunc more() { main() }\n",
		"other.go":  "package main\n\nfunc other() {}\n",
		"a_test.go": "package main\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\nfunc TestA(*testing.T) { main() }\n",
		"b_test.go": "package main_test\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\n",
	})
	if _, err := p.generate(); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		data, _ := os.ReadFile(p.replace[filepath.Join(p.dir, name)])
		return string(data)
	}
	if s := read("main.go"); !strings.Contains(s, "func hgoMain() {}") {
		t.Errorf("main.go: %s", s)
	}
	if s := read("more.go"); !strings.Contains(s, "{ hgoMain() }") {
		t.Errorf("more.go: %s", s)
	}
	if _, ok := p.replace[filepath.Join(p.dir, "other.go")]; ok {
		t.Error("other.go is in the overlay")
	}
	s := read("zzzhgo.main.go")
	if !strings.Contains(s, "{\"TestA\", TestA},") || !strings.Contains(s, "multiple_definitions_of_TestMain(m)") {
		t.Errorf("main: %s", s)
	}
}

func TestTestFilesChanged(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a_test.go", "a")
	var f testFiles
	for _, step := range []struct {
		name string
		do   func()
		want bool
	}{
		{"first", func() {}, true},
		{"nothing", func() {}, false},
		{"saved", func() { write("a_test.go", "ab") }, true},
		{"another file", func() { write("a.go", "a") }, false},
		{"a new test file", func() { write("b_test.go", "b") }, true},
		{"removed", func() { os.Remove(filepath.Join(dir, "b_test.go")) }, true},
	} {
		step.do()
		if got := f.changed(dir, false); got != step.want {
			t.Errorf("%s: %v", step.name, got)
		}
	}
}

func TestTestOutput(t *testing.T) {
	const text = "one\ntwo \x01hgo tes three"
	for size := 1; size < 60; size += 7 {
		o := newTestOutput(false)
		var run bytes.Buffer
		o.begin(&run)
		all := []byte(text + string(o.mark))
		for c := range slices.Chunk(all, size) {
			if n, err := o.Write(c); n != len(c) || err != nil {
				t.Fatal(n, err)
			}
		}
		select {
		case <-o.done:
		default:
			t.Errorf("size %d: the end was not found", size)
		}
		if run.String() != text {
			t.Errorf("size %d: %q", size, run.String())
		}
	}
	// What looks like the beginning of a mark comes when the run ends.
	o := newTestOutput(false)
	var run bytes.Buffer
	o.begin(&run)
	_, _ = o.Write(o.mark[:5])
	if run.Len() != 0 {
		t.Errorf("too early: %q", run.String())
	}
	if o.end(); run.String() != string(o.mark[:5]) {
		t.Errorf("lost: %q", run.String())
	}
}

func TestTestFlags(t *testing.T) {
	for _, tc := range []struct {
		goflags, line map[string]string
		want, err     string
	}{
		{nil, nil, "-test.paniconexit0 -test.timeout=10m0s", ""},
		{nil, map[string]string{"run": "A", "v": "true", "count": "2"}, "-test.paniconexit0 -test.run=A -test.count=2 -test.timeout=10m0s -test.v=true", ""},
		{map[string]string{"count": "1", "short": "1"}, map[string]string{"short": "false"}, "-test.paniconexit0 -test.count=1 -test.short=false -test.timeout=10m0s", ""},
		{map[string]string{"json": "true"}, map[string]string{"timeout": "90s"}, "-test.paniconexit0 -test.timeout=1m30s -test.v=test2json", ""},
		{nil, map[string]string{"vet": "off", "benchmem": "false"}, "-test.paniconexit0 -test.timeout=10m0s", ""},
		{map[string]string{"bench": "."}, nil, "", "GOFLAGS: -bench is not supported"},
		{nil, map[string]string{"c": "true"}, "", "-c is not supported"},
		{nil, map[string]string{"timeout": "1"}, "", "invalid value \"1\" for flag -timeout"},
	} {
		var r testRun
		err := r.setFlags(tc.goflags, tc.line)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%v %v: %v, want %q", tc.goflags, tc.line, err, tc.err)
			}
			continue
		}
		if got := strings.Join(r.args, " "); err != nil || got != tc.want {
			t.Errorf("%v %v: %q (%v), want %q", tc.goflags, tc.line, got, err, tc.want)
		}
	}
}

// Every flag that go test has beyond those of go build is known.
func TestTestFlagsComplete(t *testing.T) {
	out, err := exec.Command("go", "help", "testflag").Output()
	if err != nil {
		t.Skip(err)
	}
	known := map[string]bool{"cover": true, "covermode": true, "coverpkg": true} // of go build too
	for _, f := range testFlags {
		known[f.name] = true
	}
	for line := range strings.Lines(string(out)) {
		if name, ok := strings.CutPrefix(line, "\t-"); ok {
			if name = strings.Fields(name)[0]; !known[strings.TrimSuffix(name, ",")] {
				t.Errorf("-%s is unknown", name)
			}
		}
	}
}

// A toolchain that the go command downloaded is in the module cache, where it
// takes no overlay. This makes the module cache the folder that any toolchain
// is in.
func TestOverlayGo(t *testing.T) {
	clear(userVars)
	t.Cleanup(func() { clear(userVars) })
	for _, name := range []string{"GOROOT", "GOTOOLCHAIN"} {
		t.Setenv(name, os.Getenv(name)) // to have it back at the end
		_ = os.Unsetenv(name)
	}
	dir, cache := t.TempDir(), t.TempDir()
	// Not left to t.TempDir: Wine 12 follows a link when a folder with it is
	// removed, and would empty the toolchain.
	t.Cleanup(func() {
		links, _ := filepath.Glob(filepath.Join(cache, "goroot-*"))
		for _, link := range links {
			_ = os.Remove(link)
		}
	})
	bin, goroot, err := overlayGo("go", dir, cache)
	if err != nil {
		t.Fatal(err)
	}
	if _, linked := userVars["GOROOT"]; !linked {
		if bin != "go" {
			t.Errorf("got %s for a toolchain outside the module cache", bin)
		}
		t.Setenv("GOMODCACHE", filepath.Dir(goroot))
	}
	for range 2 { // the second time the link is there
		_ = os.Unsetenv("GOROOT") // as in another hgo
		if bin, _, err = overlayGo(filepath.Join(goroot, "bin", "go"), dir, cache); err != nil {
			t.Fatal(err)
		}
	}
	link := os.Getenv("GOROOT")
	if filepath.Dir(link) != cache || bin != filepath.Join(link, "bin", "go"+exeSuffix()) {
		t.Fatalf("got %s, GOROOT %s", bin, link)
	}
	replaced := filepath.Join(cache, "testing.go")
	src, err := os.ReadFile(filepath.Join(goroot, "src", "testing", "testing.go"))
	if err := errors.Join(err, os.WriteFile(replaced, src, 0o600)); err != nil {
		t.Fatal(err)
	}
	list := func(root string) (string, error) {
		overlay := filepath.Join(cache, "overlay.json")
		js, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, "src", "testing", "testing.go"): replaced}})
		if err := errors.Join(err, os.WriteFile(overlay, js, 0o600)); err != nil {
			t.Fatal(err)
		}
		return goOutput(bin, dir, nil, "list", "-overlay="+overlay, "-f", "{{.Dir}}", "testing")
	}
	if out, err := list(link); err != nil || strings.TrimSpace(out) != filepath.Join(link, "src", "testing") {
		t.Errorf("with the link: %q, %v", out, err)
	}
	if env := userEnv(&exec.Cmd{}); slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GOROOT=") || kv == "GOTOOLCHAIN=local" }) {
		t.Errorf("the user's program gets hgo's settings: %q", env)
	}
}

// A file that comes while hgo lists what the external tests embed may not be in
// the list, so hgo lists them again.
func TestFindEmbedsMeanwhile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "testdata", "a.txt"), "a")
	script := filepath.Join(t.TempDir(), "go")
	write(t, script, "#!/bin/sh\nls testdata/*.txt\nsleep 0.05\necho b > testdata/b.txt\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &testPackage{goBin: script, dir: dir, extDir: dir + "_test"}
	for i := range 2 {
		time.Sleep(30 * time.Millisecond)
		if err := p.findEmbeds(); err != nil {
			t.Fatal(err)
		}
		if now, _ := p.embedFolders(); len(p.embedded) != i+1 || (now == p.folders) != (i == 1) {
			t.Errorf("list %d: %d files, and hgo is content: %v", i, len(p.embedded), now == p.folders)
		}
	}
}

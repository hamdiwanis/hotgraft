package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/diff"
)

func TestSymbolPackage(t *testing.T) {
	for sym, want := range map[string]string{
		"strings.Title":                            "strings",
		"crypto/sha1.Sum":                          "crypto/sha1",
		"crypto/sha1.(*digest).Write":              "crypto/sha1",
		"type:crypto/internal/fips140/sha1.digest": "crypto/internal/fips140/sha1",
		"slices.Sort[go.shape.[]uint8]":            "slices",
		"example.com/a/b.F[example.com/c.T]":       "example.com/a/b",
		"go:string.\"x\"":                          "",
		"main.helper":                              "main",
		"golang.org/x/text/cases.(*Caser).String":  "golang.org/x/text/cases",
		"type:*strings.Builder":                    "strings",
		"type:[]net/http.Header":                   "net/http",
		"type:[4]example.com/a.T":                  "example.com/a",
		"type:map[string]int":                      "",
		"example.com/lib%2ev1.Hello":               "example.com/lib.v1",
		"type:*example.com/lib%2ev1.T":             "example.com/lib.v1",
	} {
		if got := SymbolPackage(sym); got != want {
			t.Errorf("SymbolPackage(%q) = %q, want %q", sym, got, want)
		}
	}
}

// go:linkname gives a function the name of another package.
func TestLinknamePackages(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"nothing": filepath.Join(dir, "gone.a")}
	for _, pkg := range []string{"runtime", "internal/poll", "os/exec"} {
		files[pkg] = filepath.Join(dir, strings.ReplaceAll(pkg, "/", "_")+".a")
		if out, err := exec.Command("go", "build", "-buildmode=archive", "-o", files[pkg], pkg).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	for sym, want := range map[string][]string{
		"syscall.runtime_BeforeFork":       {"runtime"},
		"runtime/debug.setGCPercent":       {"runtime"},
		"internal/poll.runtime_Semacquire": {"runtime"},
		"os/exec.Command":                  nil, // its own
		"syscall.nothing":                  nil,
	} {
		if got := LinknamePackages(files, []string{"main.x", sym}); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", sym, got, want)
		}
	}
}

func TestParseImports(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"a.go": "package p\n\nimport (\n\t\"fmt\"\n\t_ \"image/gif\"\n\t_ \"image/png\"\n)\n",
		"b.go": "package p\n\nimport (\n\t_ `embed`\n\t_ \"fmt\"\n\t. \"image/png\"\n)\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	imports, blank, err := parseImports(dir, []string{"a.go", "b.go"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"embed", "fmt", "image/gif", "image/png"}; !slices.Equal(imports, want) {
		t.Errorf("imports = %v, want %v", imports, want)
	}
	if want := []string{"embed", "image/gif"}; !slices.Equal(blank, want) {
		t.Errorf("only imported as _: %v, want %v", blank, want)
	}
}

func TestLangVersion(t *testing.T) {
	for in, want := range map[string]string{"1.21": "go1.21", "1.22.3": "go1.22", "1.27rc1": "go1.27", "": ""} {
		if got := langVersion(in); got != want {
			t.Errorf("langVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportsArchives(t *testing.T) {
	for v, want := range map[string]bool{
		"go1.25.14": true, "go1.27.5": true, "go1.27.5-X:jsonv2": true, "go1.27rc1": true,
		"go1.28rc1": false, "go1.28": false, "go1.28.1-X:jsonv2": false, "go1.30.2": false, "devel go1.29-1a2b3c4": false,
	} {
		if got := exportsArchives(v); got != want {
			t.Errorf("exportsArchives(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestExportData(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "p.go")
	if err := os.WriteFile(src, []byte("package p\n\nconst Limit = 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	obj := filepath.Join(dir, "p.o")
	c := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "tool", "compile", "-p", "example.com/p", "-o", obj, src)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}
	data, err := ExportData(obj)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Error("no export data")
	}
	if _, err := ExportData(src); err == nil {
		t.Error("ExportData of a source file succeeded")
	}
}

func TestWriteImportCfg(t *testing.T) {
	info := &pkgInfo{importPath: "example.com/app", archives: &archiveSet{map[string]string{
		"fmt": "/cache/fmt.a", "example.com/store": "/cache/store.a", "example.com/app": "/cache/app.a"}}}
	file := filepath.Join(t.TempDir(), "importcfg")
	if err := writeImportCfg(file, info, map[string]string{"example.com/store": "/tmp/base.o", "example.com/other": "/tmp/other.o"}); err != nil {
		t.Fatal(err)
	}
	got, err := PackageFiles(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"fmt": "/cache/fmt.a", "example.com/store": "/tmp/base.o"}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestStamp(t *testing.T) {
	dir := t.TempDir()
	mod := filepath.Join(dir, "go.mod")
	os.WriteFile(mod, []byte("module a\n"), 0o644)
	files := []string{mod, filepath.Join(dir, "go.sum")}
	a := Stamp(files)
	os.WriteFile(mod, []byte("module a\n"), 0o644) // rewritten, same content
	if Stamp(files) != a {
		t.Error("stamp changed when only the modification time did")
	}
	os.WriteFile(mod, []byte("module a\n\nrequire b v1.0.0\n"), 0o644)
	if Stamp(files) == a {
		t.Error("stamp did not change with go.mod")
	}
}

// The go command has to be asked again when, and only when, something it
// looks at changed.
func TestSourceStamp(t *testing.T) {
	const src = "package a\n\nimport (\n\t\"embed\"\n\tx `example.com/x`\n)\n\n//go:embed static \"with space.txt\"\nvar files embed.FS\n\nfunc F() int { return x.N }\n"
	base := map[string]string{
		"a.go": src, "b.go": "//go:build linux\n\npackage a\n", "a_test.go": "package a\n",
		"static/one.txt": "1", "static/sub/two.txt": "2", "with space.txt": "3", "other.txt": "4",
	}
	// The names of embedded files are part of the stamp, so every version
	// has to be in the same folder.
	dir := filepath.Join(t.TempDir(), "p")
	stampOf := func(t *testing.T, edit map[string]string) string {
		t.Helper()
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		files := maps.Clone(base)
		maps.Copy(files, edit)
		for name, data := range files {
			f := filepath.Join(dir, filepath.FromSlash(name))
			if data == "" {
				continue // deleted
			}
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		s, err := sourceStamp(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := stampOf(t, nil)
	for _, tc := range []struct {
		name string
		edit map[string]string
		same bool
	}{
		{"function body", map[string]string{"a.go": strings.Replace(src, "x.N", "x.N + 1", 1)}, true},
		{"test file", map[string]string{"b_test.go": "package a\n"}, true},
		{"editor's lock and backup files", map[string]string{".#a.go": "x", "_a.go": "x", "a.go~": "x"}, true},
		{"editor's files beside an embedded file", map[string]string{"static/one.txt~": "x", "static/#one.txt#": "x", "static/.one.txt.swp": "x"}, true},
		{"file that is not embedded", map[string]string{"more.txt": "5"}, true},
		{"contents of an embedded file", map[string]string{"static/one.txt": "11"}, true},
		{"new import", map[string]string{"a.go": strings.Replace(src, "\t\"embed\"", "\t\"embed\"\n\t\"fmt\"", 1)}, false},
		{"new file", map[string]string{"c.go": "package a\n"}, false},
		{"build constraint", map[string]string{"b.go": "//go:build darwin\n\npackage a\n"}, false},
		{"package name", map[string]string{"b.go": "//go:build linux\n\npackage b\n"}, false},
		{"assembly file", map[string]string{"add_arm64.s": "TEXT"}, false},
		{"embed pattern", map[string]string{"a.go": strings.Replace(src, "embed static", "embed static other.txt", 1)}, false},
		{"embedded file added", map[string]string{"static/sub/three.txt": "3"}, false},
		{"embedded file deleted", map[string]string{"with space.txt": ""}, false},
	} {
		if got := stampOf(t, tc.edit) == want; got != tc.same {
			t.Errorf("%s: same stamp = %v, want %v", tc.name, got, tc.same)
		}
	}
}

func TestEmbedPatterns(t *testing.T) {
	got := embedPatterns("a.txt  \"b c.txt\" `d e` all:static/*\t\"x\\\"y\"")
	if want := []string{"a.txt", "b c.txt", "d e", "all:static/*", "x\"y"}; !slices.Equal(got, want) {
		t.Errorf("embedPatterns = %q, want %q", got, want)
	}
}

// module writes a module of files, with go.mod, and returns its folder.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		write(t, dir, name, data)
	}
	return dir
}

// settle waits until what is in dirs is older than now. A Builder does not
// keep what it learns about files saved after it asked, and on Windows the
// clock lags behind the times that files get.
func settle(t *testing.T, dirs ...string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); slices.ContainsFunc(dirs, func(d string) bool { return changedSince(d, time.Now()) }); {
		if time.Now().After(end) {
			t.Fatal("the files' times stay ahead of the clock")
		}
		time.Sleep(time.Millisecond)
	}
}

// compileQuick compiles the package in dir. The report about closures may still
// be under way when that returns, so the test waits for it before it removes
// its temporary folders.
func compileQuick(t *testing.T, b *Builder, dir, out string) (*Result, error) {
	res, err := b.Compile(context.Background(), dir, out, nil, 2)
	if err == nil {
		t.Cleanup(func() { res.Captures() })
	}
	return res, err
}

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	f := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

var goBin = filepath.Join(runtime.GOROOT(), "bin", "go")

// What is compiled must use the archives the program was linked from, and a
// dependency that is not what it was calls for a restart.
func TestBuilder(t *testing.T) {
	const dep = "package dep\n\ntype T struct{ A, B int }\n"
	dir := module(t, map[string]string{
		"go.mod":       "module example.com/app\n\ngo 1.25\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
		"main.go":      "package main\n\nimport \"example.com/app/lib\"\n\nfunc main() { println(lib.F()) }\n",
		"lib/lib.go":   "package lib\n\nimport \"example.com/dep\"\n\nfunc F() int { return dep.T{B: 2}.B }\n",
		"dep/go.mod":   "module example.com/dep\n\ngo 1.25\n",
		"dep/dep.go":   dep,
		"new/new.go":   "package new\n\nfunc N() int { return 1 }\n",
		"cgo/cgo.go":   "package cgo\n\nimport \"C\"\n\nimport \"fmt\"\n\nvar _ = fmt.Sprint\n",
		"cgo/plain.go": "package cgo\n",
	})
	lib := filepath.Join(dir, "lib")
	settle(t, dir, lib)
	b := &Builder{Go: goBin}
	own, err := b.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{dir: "example.com/app", lib: "example.com/app/lib"}; !maps.Equal(own, want) {
		t.Errorf("Load = %v, want %v", own, want)
	}
	if got, want := b.Deps("example.com/app"), map[string]bool{"example.com/app": true, "example.com/app/lib": true}; !maps.Equal(got, want) {
		t.Errorf("Deps = %v, want %v", got, want)
	}
	res, err := compileQuick(t, b, lib, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if res.Listed != 0 || res.PkgPath != "example.com/app/lib" || !slices.Equal(res.Imports, []string{"example.com/dep"}) {
		t.Errorf("result = %+v", res)
	}
	files, err := PackageFiles(res.ImportCfg)
	if err != nil {
		t.Fatal(err)
	}

	// The dependency changes on disk. As long as nothing else does, patches
	// are compiled against what the program has.
	write(t, dir, "dep/dep.go", strings.Replace(dep, "A, B int", "S string; A, B int", 1))
	write(t, dir, "lib/lib.go", "package lib\n\nimport \"example.com/dep\"\n\nfunc F() int { return dep.T{B: 3}.B }\n")
	if res, err = compileQuick(t, b, lib, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if now, _ := PackageFiles(res.ImportCfg); now["example.com/dep"] != files["example.com/dep"] {
		t.Error("compiled against a dependency the program was not linked from")
	}

	// A new import: the go command has to be asked, and finds out.
	write(t, dir, "lib/lib.go", "package lib\n\nimport (\n\t\"example.com/app/new\"\n\t\"example.com/dep\"\n)\n\nfunc F() int { return dep.T{B: 3}.B + new.N() }\n")
	_, err = compileQuick(t, b, lib, t.TempDir())
	var changed *DepsChanged
	if !errors.As(err, &changed) || !slices.Equal(changed.Packages, []string{"example.com/dep"}) {
		t.Fatalf("Compile = %v, want example.com/dep changed", err)
	}
	write(t, dir, "dep/dep.go", dep)
	if own, err = b.Own(lib); err != nil {
		t.Fatal(err)
	}
	if own[filepath.Join(dir, "new")] != "example.com/app/new" {
		t.Errorf("Own = %v, want example.com/app/new in it", own)
	}

	// Its compile errors look like any other's.
	write(t, dir, "lib/lib.go", "package lib\n\nimport \"strings\"\n\nfunc F() int { return strings.Nope }\n")
	var ce *CompileError
	if _, err = compileQuick(t, b, lib, t.TempDir()); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "undefined: strings.Nope") || strings.Contains(ce.Msg, "# ") {
		t.Errorf("Compile = %v, want a compile error", err)
	}

	if _, err := exec.LookPath("cc"); err == nil && runtime.GOOS != "windows" {
		if _, err := compileQuick(t, b, filepath.Join(dir, "cgo"), t.TempDir()); !errors.Is(err, ErrCgo) {
			t.Errorf("Compile of a cgo package = %v, want ErrCgo", err)
		}
	}
}

// Patches are compiled like the program, with -debug and without: otherwise
// everything in the package would look changed.
func TestDebug(t *testing.T) {
	const pkg = "example.com/app/lib"
	dir := module(t, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": "package main\n\nimport \"example.com/app/lib\"\n\nfunc main() { println(lib.F(1)()) }\n",
		"lib/lib.go": "package lib\n\nfunc F(x int) func() int {\n\ty := x * 2\n\tz := y + 1\n\treturn func() int { return y * z }\n}\n" +
			"\nfunc G(s string) byte { return last([]byte(s)) }\n\nfunc last(b []byte) byte { return b[len(b)-1] }\n",
	})
	lib := filepath.Join(dir, "lib")
	var objects []diff.Object
	for _, flags := range []string{DevGCFlags, "-N " + DevGCFlags} {
		b := &Builder{Go: goBin, GCFlags: flags}
		if _, err := b.Load(dir); err != nil {
			t.Fatal(err)
		}
		if out, err := Run(dir, nil, goBin, "build", "-gcflags=all="+flags, "-o", filepath.Join(t.TempDir(), "app"), "."); err != nil {
			t.Fatal(err, string(out))
		}
		res, err := b.Compile(t.Context(), lib, t.TempDir(), nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		if caps := res.Captures(); len(caps) != 1 {
			t.Errorf("%s: captures = %v, want those of one closure", flags, caps)
		}
		patch := diff.Object{File: res.Object, Captures: res.Captures}
		objects = append(objects, patch)
		d, err := diff.Objects(diff.Object{File: b.linked[pkg], Captures: res.Captures}, patch, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Changed) > 0 {
			t.Errorf("%s: %v differ from what the program was linked from", flags, d.Changed)
		}
	}
	d, err := diff.Objects(objects[0], objects[1], pkg)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changed) == 0 {
		t.Error("-N changes nothing")
	}
}

// Packages are compiled at the same time, into the same folder.
func TestCompileParallel(t *testing.T) {
	files := map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n"}
	main := "package main\n\nimport (\n"
	names := []string{"a/b_c", "a_b/c", "x/util", "y/util"} // names that could clash
	for _, n := range names {
		files[n+"/p.go"] = "package p\n\nimport \"fmt\"\n\nfunc F() string { return fmt.Sprint(\"" + n + "\") }\n"
		main += "\t_ \"example.com/app/" + n + "\"\n"
	}
	files["main.go"] = main + ")\n\nfunc main() {}\n"
	dir := module(t, files)
	b := &Builder{Go: goBin}
	if _, err := b.Load(dir); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var wg sync.WaitGroup
	objs := make([]string, len(names))
	for i, n := range names {
		wg.Go(func() {
			res, err := compileQuick(t, b, filepath.Join(dir, filepath.FromSlash(n)), out)
			if err != nil {
				t.Error(err)
				return
			}
			objs[i] = res.Object
		})
	}
	wg.Wait()
	for i, n := range names {
		if data, _ := os.ReadFile(objs[i]); !strings.Contains(string(data), n) {
			t.Errorf("%s: object %q is another package's", n, objs[i])
		}
	}
}

// Without a home folder the cache is in the temp folder, which others may
// share.
func TestCacheDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the temp folder is the user's own")
	}
	tmp := t.TempDir()
	for k, v := range map[string]string{"HOME": "", "XDG_CACHE_HOME": "", "TMPDIR": tmp} {
		t.Setenv(k, v)
	}
	dir, err := CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 || filepath.Dir(dir) != tmp {
		t.Fatalf("CacheDir = %s, %v (%v)", dir, fi, err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if dir, err := CacheDir(); err == nil {
		t.Errorf("CacheDir = %s, though others can write to it", dir)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if dir, err := CacheDir(); err != nil || !strings.HasPrefix(dir, home) {
		t.Errorf("CacheDir = %s, %v, want it in %s", dir, err, home)
	}
}

// A quick compilation gives the same object and the same report.
func TestCompileQuick(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/quick\n\ngo 1.25\n")
	write("a.go", "package quick\n\nvar hs []func() string\n\nfunc F(a, b string) {\n\tprintln(b)\n\ths = append(hs, func() string { return a })\n}\n")
	write("b.go", "package quick\n\nfunc G(n int) func() int {\n\treturn func() int { n++; return n }\n}\n")
	b := &Builder{Go: goBin}
	slow, err := b.Compile(t.Context(), dir, t.TempDir(), nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	quick, err := b.Compile(t.Context(), dir, out, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if caps := quick.Captures(); len(caps) != 2 || !maps.Equal(caps, slow.Captures()) {
		t.Errorf("captures = %q, want %q", caps, slow.Captures())
	}
	want := []diff.Leak{{Param: 0, Name: "a", To: "heap"}} // b is only printed
	if leaks := quick.Leaks(); !slices.Equal(leaks.Funcs["F"], want) || !reflect.DeepEqual(leaks, slow.Leaks()) {
		t.Errorf("leaks = %v, want %v", leaks, slow.Leaks())
	}
	for at, desc := range quick.Captures() {
		if !strings.HasPrefix(desc, "heap ") {
			t.Errorf("%s: %q does not come from the compiler", at, desc)
		}
	}
	x, err1 := os.ReadFile(slow.Object)
	y, err2 := os.ReadFile(quick.Object)
	if err1 != nil || err2 != nil || !bytes.Equal(x, y) {
		t.Errorf("objects differ (%v, %v)", err1, err2)
	}

	write("b.go", "package quick\n\nfunc G( {\n")
	var ce *CompileError
	if _, err := b.Compile(t.Context(), dir, out, nil, 2); !errors.As(err, &ce) || strings.Contains(ce.Msg, out) {
		t.Errorf("err = %v", err)
	}
}

// An editor that formats on save writes the file again while the first
// version compiles: the result is all of the second.
func TestCompileWhileSaving(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "a.go")
	body := "package saving\n\nvar h func() string\n\nfunc F(a, b string) { h = func() string { return %s } }\n"
	for f, s := range map[string]string{
		filepath.Join(dir, "go.mod"): "module example.com/saving\n\ngo 1.25\n",
		src:                          fmt.Sprintf(body, "a"),
		filepath.Join(dir, "next"):   fmt.Sprintf(body, "b"),
		filepath.Join(dir, "go"): "#!/bin/sh\n\"" + goBin + "\" \"$@\"\nx=$?\n" +
			"[ \"$2\" = compile ] && [ -f '" + filepath.Join(dir, "next") + "' ] && mv '" + filepath.Join(dir, "next") + "' '" + src + "' 2>/dev/null\nexit $x\n",
	} {
		if err := os.WriteFile(f, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b := &Builder{Go: filepath.Join(dir, "go")}
	for _, cores := range []int{2, 1} {
		res, err := b.Compile(t.Context(), dir, t.TempDir(), nil, cores)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "next")); err == nil {
			t.Fatal("the file was not saved during the compilation")
		}
		want, err := (&Builder{Go: goBin}).Compile(t.Context(), dir, t.TempDir(), nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(res.Captures(), want.Captures()) || len(want.Captures()) != 1 {
			t.Errorf("%d cores: captures = %q, want %q", cores, res.Captures(), want.Captures())
		}
		x, _ := os.ReadFile(res.Object)
		if y, _ := os.ReadFile(want.Object); !bytes.Equal(x, y) {
			t.Errorf("%d cores: the object is of the first version", cores)
		}
		// Once more, with one core.
		if err := os.WriteFile(src, []byte(fmt.Sprintf(body, "a")), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "next"), []byte(fmt.Sprintf(body, "b")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Current tells whether a result is still of what is on disk.
func TestCurrent(t *testing.T) {
	const src = "package a\n\nimport \"example.com/app/b\"\n\nfunc F() int { return b.F() + 1 }\n\nfunc g(int) int\n"
	const asm = "TEXT ·g(SB), 4, $0-16\n\tRET\n"
	dir := module(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.25\n",
		"a/a.go": src,
		"a/a.s":  asm,
		"b/b.go": "package b\n\nfunc F() int { return 1 }\n",
	})
	a := filepath.Join(dir, "a")
	settle(t, dir, a, filepath.Join(dir, "b"))
	b := &Builder{Go: goBin}
	res, err := compileQuick(t, b, a, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, data string
		want             bool
	}{
		{"nothing", "", "", true},
		{"saved without a change", "a/a.go", src, true},
		{"a body", "a/a.go", strings.Replace(src, "+ 1", "+ 2", 1), false},
		{"back", "a/a.go", src, true},
		{"assembly", "a/a.s", asm + "\n", false},
		{"assembly back", "a/a.s", asm, true},
		{"a package it imports", "b/b.go", "package b\n\nfunc F() int { return 2 }\n", true}, // for the caller to see
		{"another file", "a/b.go", "package a\n", false},
	} {
		if tc.file != "" {
			write(t, dir, tc.file, tc.data)
		}
		if got := b.Current(res); got != tc.want {
			t.Errorf("%s: current is %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCompileSnapshot: while the compilers and the assembler run, the files are
// of another version, and before and after that of the same. All that comes out
// is of this one.
func TestCompileSnapshot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script for the go command")
	}
	src := func(s, captured string) string {
		return "package a\n\nfunc F(x, y int) func() int { println(\"" + s + "\"); return func() int { return " + captured + " } }\n\nfunc g(int) int\n"
	}
	asm := func(name string) string { return "TEXT ·" + name + "(SB), 4, $0-16\n\tRET\n" }
	files := map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "a/a.go": src("the version", "x"), "a/a.s": asm("g")}
	dir, keep := module(t, files), t.TempDir()
	a := filepath.Join(dir, "a")
	settle(t, dir, a)
	write(t, keep, "between/a.go", src("another one", "x + y"))
	write(t, keep, "between/a.s", asm("other"))
	write(t, keep, "go", "#!/bin/sh\nif [ \"$1\" != tool ]; then exec "+goBin+" \"$@\"; fi\ncp "+keep+"/between/* "+a+"\n"+
		goBin+" \"$@\"\nstatus=$?\ncp "+keep+"/same/* "+a+"\nexit $status\n")
	write(t, keep, "same/a.go", files["a/a.go"])
	write(t, keep, "same/a.s", files["a/a.s"])
	if err := os.Chmod(filepath.Join(keep, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cores := range []int{1, 2} {
		b := &Builder{Go: filepath.Join(keep, "go")}
		res, err := b.Compile(t.Context(), a, t.TempDir(), nil, cores)
		if err != nil {
			t.Fatal(err)
		}
		for file, want := range map[string]string{res.Object: "the version", res.Files[0]: files["a/a.go"], filepath.Join(filepath.Dir(res.ImportCfg), "symabis"): "a.g "} {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), want) || strings.Contains(string(data), "another one") {
				t.Errorf("%d cores: %s has the wrong version", cores, filepath.Base(file))
			}
		}
		if c := fmt.Sprint(res.Captures()); !strings.Contains(c, "x") || strings.Contains(c, "y") {
			t.Errorf("%d cores: captures %s, want x only", cores, c)
		}
		if !b.Current(res) || !res.Unchanged() {
			t.Errorf("%d cores: not current", cores)
		}
	}
}

// When ctx ends, Compile does not wait for the compilers.
func TestCompileCanceled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	dir := module(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.25\n",
		"a.go":   "package app\n",
	})
	tools := t.TempDir()
	started, goCmd := filepath.Join(tools, "started"), filepath.Join(tools, "go")
	if err := os.WriteFile(goCmd, []byte("#!/bin/sh\n[ \"$2\" = compile ] && echo >> '"+started+"' && exec sleep 60\nexec \""+goBin+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &Builder{Go: goCmd}
	for _, cores := range []int{1, 2} {
		os.Remove(started)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			defer cancel()
			for range 3000 {
				if data, _ := os.ReadFile(started); len(data) == cores {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		t0 := time.Now()
		if res, err := b.Compile(ctx, dir, t.TempDir(), nil, cores); res != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("%d cores: %v, %v", cores, res, err)
		}
		if d := time.Since(t0); d > 25*time.Second {
			t.Errorf("%d cores: it took %v", cores, d)
		}
	}
}

// With Refresh, what all packages share is looked up once. A change of go.mod
// that alters no dependency makes one go list do for all.
func TestRefresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	files := map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": "package main\n\nimport (\n"}
	var dirs []string
	for _, n := range []string{"a", "b", "c", "d"} {
		files[n+"/"+n+".go"] = "package " + n + "\n\nimport _ \"strings\"\n"
		files["main.go"] += "\t_ \"example.com/app/" + n + "\"\n"
		dirs = append(dirs, n)
	}
	files["main.go"] += ")\n\nfunc main() {}\n"
	dir := module(t, files)
	for i, n := range dirs {
		dirs[i] = filepath.Join(dir, n)
	}
	tools := t.TempDir()
	lists, goCmd := filepath.Join(tools, "lists"), filepath.Join(tools, "go")
	if err := os.WriteFile(goCmd, []byte("#!/bin/sh\n[ \"$1\" = list ] && echo >> '"+lists+"'\nexec \""+goBin+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settle(t, append(dirs, dir)...)
	b := &Builder{Go: goCmd}
	if _, err := b.Load(dir); err != nil {
		t.Fatal(err)
	}
	ask := func(name string, want int) {
		t.Helper()
		os.Remove(lists)
		var wg sync.WaitGroup
		for _, d := range dirs {
			wg.Go(func() {
				if imports, err := b.Imports(d); err != nil || !slices.Equal(imports, []string{"strings"}) {
					t.Errorf("%s: %v, %v", name, imports, err)
				}
			})
		}
		wg.Wait()
		// From Go 1.28 on, one question to go list is several commands.
		if data, _ := os.ReadFile(lists); len(data) > 0 != (want > 0) || exportsArchives(runtime.Version()) && len(data) != want {
			t.Errorf("%s: go list ran %d times, want %d", name, len(data), want)
		}
	}
	ask("nothing changed", 0)
	b.Refresh()
	ask("nothing changed", 0)
	write(t, dir, "go.mod", files["go.mod"]+"\n// a comment\n")
	ask("before Refresh", 0)
	b.Refresh()
	ask("go.mod changed", 1)
	b.Refresh()
	ask("after that", 0)
}

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// TestCheckValues asks whether a variable can be set, in a program of a few
// packages.
func TestCheckValues(t *testing.T) {
	dir := t.TempDir()
	// compiled compiles a package without imports.
	compile := func(s *session, src string) *compiled {
		t.Helper()
		file := filepath.Join(dir, s.importPath+".go")
		if err := os.WriteFile(file, []byte("package "+s.importPath+"\n\n"+src), 0o600); err != nil {
			t.Fatal(err)
		}
		object := filepath.Join(dir, s.importPath+".o")
		out, err := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "tool", "compile", "-p", s.importPath, "-l", "-o", object, file).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		p, err := diff.PointersIn([]string{file})
		if err != nil {
			t.Fatal(err)
		}
		return &compiled{s: s, res: &build.Result{PkgPath: s.importPath, ImportPath: s.importPath, Object: object}, pointers: p}
	}
	value := func(shrinks bool, names ...string) *diff.Result {
		d := &diff.Result{}
		for _, name := range names {
			d.Values = append(d.Values, diff.Value{Value: proto.Value{Name: name, Shrinks: shrinks}})
		}
		return d
	}
	behind := func(d *diff.Result, names ...string) *diff.Result { d.Behind = names; return d }
	list := objectsDiff(t, dir, "var List = []int{1, 2}\n", "var List = []int{1, 3}\n")
	lib := &session{importPath: "lib"}
	c := compile(lib, "var A = 1\n\nvar B = 2\n\nvar C = [2]int{}\n\nvar D = B\n\nfunc init() { println(A) }\n\nfunc F() *[2]int { return &C }\n")
	app := &session{importPath: "app", pkgPath: "app", imports: []string{"lib"}, imported: map[string]bool{"lib": true}}
	app.base = compile(app, "func init() {}\n").res.Object
	other := &session{importPath: "other", cgo: true}

	for _, tc := range []struct {
		name     string
		d        *diff.Result
		sessions []*session
		want     string
	}{
		{"nothing", &diff.Result{}, nil, ""},
		{"free", value(false, "lib.C"), []*session{lib, app, other}, ""},
		{"init", value(false, "lib.A", "lib.C"), []*session{lib, app}, "initial value changed, and an init function in lib may have used the old one: lib.A"},
		{"pointer", value(true, "lib.C"), []*session{lib, app}, "initial value got shorter, and code has a pointer to it: lib.C"},
		{"cgo", value(false, "lib.C"), []*session{lib, app, {importPath: "c", imports: []string{"app"}, cgo: true}},
			"initial value changed, and c may have used the old one at startup (it uses cgo): lib.C"},
		{"pointer in another package", value(true, "lib.X"), []*session{lib, {importPath: "app", pkgPath: "app", imports: []string{"lib"}, base: app.base, imported: map[string]bool{"lib": true},
			pointers: diff.Pointers{"X": true}}}, "initial value got shorter, and code has a pointer to it: lib.X"},
		{"a slice", list, []*session{lib, {importPath: "app", pkgPath: "app", imports: []string{"lib"}, base: app.base, imported: map[string]bool{"lib": true},
			pointers: diff.Pointers{"List": false}}}, ""},
		{"a slice, and a pointer to an element", list, []*session{lib, {importPath: "app", pkgPath: "app", imports: []string{"lib"}, base: app.base, imported: map[string]bool{"lib": true},
			pointers: diff.Pointers{"[List]": false}}}, "initial value changed, and code has a pointer to an element: lib.List"},
		{"removed code", behind(value(true, "lib.X", "lib.Y"), "lib.X"), []*session{lib, app}, "initial value got shorter, and code that is no longer in the source may still use it: lib.X"},
		{"removed code, not shorter", behind(value(false, "lib.X"), "lib.X"), []*session{lib, app}, ""},
		{"code removed earlier", value(true, "lib.X"), []*session{lib, {importPath: "other", pkgPath: "other", base: app.base, behind: map[string]bool{"lib.X": true}}},
			"initial value got shorter, and code that is no longer in the source may still use it: lib.X"},
		{"pointer to a variable of the same name", value(true, "lib.X"), []*session{lib, {importPath: "unrelated", pointers: diff.Pointers{"X": true}}}, ""},
	} {
		err := checkValues(edit{c, tc.d}, tc.d.Values, []edit{{c, tc.d}}, tc.sessions, nil)
		got := ""
		if err != nil {
			if !errors.Is(err, errNeedsRestart) {
				t.Errorf("%s: %v", tc.name, err)
			}
			got = strings.Join(reasons(err), "; ")
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// objectsDiff compares two versions of package lib.
func objectsDiff(t *testing.T, dir string, srcs ...string) *diff.Result {
	t.Helper()
	var objs []diff.Object
	for i, src := range srcs {
		file := filepath.Join(dir, fmt.Sprintf("v%d.go", i))
		if err := os.WriteFile(file, []byte("package lib\n\n"+src), 0o600); err != nil {
			t.Fatal(err)
		}
		object := strings.TrimSuffix(file, ".go") + ".o"
		if out, err := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "tool", "compile", "-p", "lib", "-l", "-o", object, file).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		objs = append(objs, diff.Object{File: object})
	}
	d, err := diff.Objects(objs[0], objs[1], "lib")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestCheckWhich checks which variables count as changed.
func TestCheckWhich(t *testing.T) {
	dir := t.TempDir()
	const decls = "\n\nfunc one() int { return 1 }\n\nvar version = "
	builder := &build.Builder{Flags: build.Flags{LinkVars: []string{"lib.version"}}}
	for _, tc := range []struct {
		old, new string
		same     bool
		want     string // the variables, or the error
	}{
		{"var limit = 1" + decls + `"a"`, "var limit = 2" + decls + `"a"`, false, "lib.limit"},
		{"var limit = 1" + decls + `"a"`, "var limit = 2" + decls + `"b"`, false, "lib.limit"},
		{"var limit = 1" + decls + `"a"`, "var limit = 1" + decls + `"b"`, false, ""}, // -X gives it a value
		{"var limit = 1" + decls + `"a"`, "var limit = one()" + decls + `"a"`, false, "change needs a restart: initial value changed: lib.limit; initialization changed: lib.init"},
		// The package is only compiled for other functions that it calls.
		{"var limit = 1" + decls + `"a"`, "var limit = 2" + decls + `"a"`, true, ""},
		{"var limit = 1" + decls + `"a"`, "var limit = one()" + decls + `"a"`, true, ""},
	} {
		objectsDiff(t, dir, tc.old, tc.new)
		s := &session{importPath: "lib", pkgPath: "lib", base: filepath.Join(dir, "v0.o"), builder: builder}
		c := &compiled{s: s, same: tc.same, res: &build.Result{PkgPath: "lib", ImportPath: "lib", Object: filepath.Join(dir, "v1.o")}}
		d, err := s.check(c)
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = strings.Join(varsOf(d), " ")
		}
		if got != tc.want {
			t.Errorf("%q to %q, the same source: %v: got %q, want %q", tc.old, tc.new, tc.same, got, tc.want)
		}
	}
}

func TestStartupCode(t *testing.T) {
	for sym, want := range map[string]string{
		"main.init":                      "the initialization of variables in main",
		"main.init.0":                    "an init function in main",
		"example.com/app/lib.map.init.1": "the initialization of variables in lib",
		"example.com/lib%2ev1.init.2":    "an init function in lib.v1",
		"example.com/app.TestMain":       "app.TestMain, which runs only once,",
		"example.com/app.initial":        "app.initial, which runs only once,",
	} {
		if got := startupCode(sym); got != want {
			t.Errorf("%s: %q, want %q", sym, got, want)
		}
	}
}

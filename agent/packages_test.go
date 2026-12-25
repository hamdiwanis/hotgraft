package agent

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog/app"
	"github.com/hamdiwanis/hotgraft/internal/testprog/lib"
	"github.com/hamdiwanis/hotgraft/reload"
)

const libPkg, appPkg = progPkg + "/lib", progPkg + "/app"

// save compiles packages, each against the ones before it.
type save struct {
	t       *testing.T
	dir     string
	cfg     string
	req     proto.Request
	objects map[string]string
}

func newSave(t *testing.T) *save {
	t.Helper()
	as, err := exports()
	if err != nil {
		t.Fatal(err)
	}
	s := &save{t: t, dir: t.TempDir(), objects: map[string]string{}}
	for _, a := range as {
		s.cfg += fmt.Sprintf("packagefile %s=%s\n", a.PkgPath, a.Path)
	}
	return s
}

// compile compiles src as package pkg and returns the object.
func (s *save) compile(pkg, src string) string {
	s.t.Helper()
	name := fmt.Sprintf("%s%d", filepath.Base(pkg), len(s.objects))
	file, cfg, obj := filepath.Join(s.dir, name+".go"), filepath.Join(s.dir, name+".cfg"), filepath.Join(s.dir, name+".o")
	if err := errors.Join(os.WriteFile(file, []byte(src), 0o600), os.WriteFile(cfg, []byte(s.cfg), 0o600)); err != nil {
		s.t.Fatal(err)
	}
	if out, err := exec.Command("go", "tool", "compile", "-l", "-p", pkg, "-importcfg", cfg, "-o", obj, file).CombinedOutput(); err != nil {
		s.t.Fatalf("compile: %v\n%s", err, out)
	}
	s.cfg += fmt.Sprintf("packagefile %s=%s\n", pkg, obj)
	s.objects[pkg] = obj
	return obj
}

// edit adds testprog's package pkg, with the replacements (old, new, ...), to
// the request, to patch funcs.
func (s *save) edit(pkg, funcs string, edits ...string) *save {
	s.t.Helper()
	name := filepath.Base(pkg)
	b, err := os.ReadFile(filepath.Join("../internal/testprog", name, name+".go"))
	if err != nil {
		s.t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for i := 0; i < len(edits); i += 2 {
		if n := strings.Count(src, edits[i]); n != 1 {
			s.t.Fatalf("%q is in %s %d times, want 1", edits[i], name, n)
		}
		src = strings.Replace(src, edits[i], edits[i+1], 1)
	}
	p := proto.Package{Object: s.compile(pkg, src), PkgPath: pkg}
	for f := range strings.FieldsSeq(funcs) {
		if !strings.Contains(f, "/") {
			f = pkg + "." + f
		}
		p.Funcs = append(p.Funcs, f)
	}
	s.req.Packages = append(s.req.Packages, p)
	s.req.Affected = append(s.req.Affected, pkg)
	return s
}

// back patches the original code in when the test ends.
func back(t *testing.T) {
	t.Cleanup(func() {
		apply(t, newSave(t).edit(libPkg, "Get List Unchanged Pair[go.shape.int] (*Thing).Add").
			edit(appPkg, "Get Use Pairs Total "+libPkg+".Pair[go.shape.int]").req)
		for _, got := range []string{lib.Get(), app.Get(), app.Use()} {
			if got != "one" {
				t.Errorf("after patching the original back: %q, want one", got)
			}
		}
	})
}

// state is what the agent has recorded about its patches.
func state() string {
	return fmt.Sprint(len(shared), loadedFuncs, moved, initedPkgs)
}

// What one package of a patch uses may be new in another, and both may bring
// the same type or instance of a generic function.
func TestApplyPackages(t *testing.T) {
	back(t)
	s := newSave(t).edit(libPkg, "Get",
		`Get() string { return Name }`, `Get() string { return fmt.Sprint(New(), Pair("x"), any(Point{1, 2}), more) }

func New() string { return List2()[1] }

func List2() []string { return []string{"new a", "new b", "new c"} }

type Point struct{ X, Y int }

func (p Point) String() string { return fmt.Sprint("point ", p.X, p.Y) }

var more = 7

func More() int { more++; return more }`,
		`const Name = "one"`, "import \"fmt\"\n\nconst Name = \"two\"")
	s.edit(appPkg, "Get Use",
		`import "github.com/hamdiwanis/hotgraft/internal/testprog/lib"`, "import (\n\t\"fmt\"\n\n\t\"github.com/hamdiwanis/hotgraft/internal/testprog/lib\"\n)",
		"return lib.Name", `return fmt.Sprint(lib.Name, lib.New(), lib.Pair("x"), any(lib.Point{3, 4}), lib.More())`)
	apply(t, s.req)
	for range 2 {
		runtime.GC()
	}
	if got, want := app.Use(), "new b[x x] point 1 2 7"; got != want {
		t.Errorf("lib.Get: got %q, want %q", got, want)
	}
	if got, want := app.Get(), "twonew b[x x] point 3 4 8"; got != want {
		t.Errorf("app.Get: got %q, want %q", got, want)
	}
	if got, want := lib.Get(), "new b[x x] point 1 2 8"; got != want {
		t.Errorf("the packages don't share the new variable: got %q, want %q", got, want)
	}

	// The next patch finds all that where it is.
	n := loadedFuncs[libPkg+".New"]
	apply(t, newSave(t).edit(libPkg, "New", `Get() string { return Name }`, `Get() string { return Name }

func New() string { return "newer" }`).req)
	if got, want := app.Get(), "twonewer[x x] point 3 4 9"; got != want || len(n) != 1 {
		t.Errorf("after a patch of the new function: got %q, want %q (%d copies)", got, want, len(n))
	}
}

// Whatever goes wrong, and in whichever package, the others are not patched
// either, and nothing of the patch is in the way of the next.
func TestApplyPackagesFails(t *testing.T) {
	back(t)
	old := lib.Get() + app.Get()
	if n := app.Pairs(); n != 2 { // the program has it
		t.Fatal(n)
	}
	edited := func() *save {
		return newSave(t).edit(libPkg, "Get", `"one"`, `"two"`).edit(appPkg, "Get Pairs")
	}
	before := state()
	for _, tc := range []struct {
		name string
		fail func(*proto.Request)
		want string
	}{
		{"function missing", func(r *proto.Request) {
			r.Packages[1].Funcs = append(r.Packages[1].Funcs, appPkg+".Missing")
			hostSyms[appPkg+".Missing"] = hostSyms[appPkg+".Get"]
		}, "not found"},
		{"object missing", func(r *proto.Request) { r.Packages[1].Object += ".gone" }, "read object"},
		{"code missing", func(r *proto.Request) {
			s := newSave(t).edit(libPkg, "")
			s.compile("example.com/x", "package x\n\nfunc F() int { return 1 }\n")
			s.edit(appPkg, "Pairs", `import "`, "import \"example.com/x\"\nimport \"", "len(lib.Pair(1))", "x.F()")
			r.Packages[1] = s.req.Packages[1]
		}, "unresolved symbols"},
		// Only the redirect fails, after everything is loaded.
		{"redirect", func(r *proto.Request) { hostSyms[appPkg+".Pairs"]++ }, "not a function entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			syms := maps.Clone(hostSyms)
			defer func() { hostSyms = syms }()
			req := edited().req
			if hostSyms == nil {
				t.Skip("needs the program's symbols: run the whole test")
			}
			tc.fail(&req)
			if resp := Apply(req); resp.OK || !strings.Contains(resp.Error, tc.want) {
				t.Errorf("got %+v, want an error with %q", resp, tc.want)
			}
			if got := lib.Get() + app.Get(); got != old {
				t.Errorf("after the failure: %q, want %q", got, old)
			}
			if now := state(); now != before {
				t.Errorf("the failure changed what the agent has recorded:\n%s\n%s", before, now)
			}
		})
	}
	apply(t, edited().req)
	if got := lib.Get() + app.Get(); got != "twotwo" {
		t.Errorf("a patch after the failures: %q, want twotwo", got)
	}
}

// Under load, all functions change in one moment: once a goroutine has seen new
// code anywhere, it sees no old code any more.
func TestApplyPackagesAtOnce(t *testing.T) {
	back(t)
	var stop, bad atomic.Bool
	var wg sync.WaitGroup
	for range max(2, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			last := "one"
			for !stop.Load() {
				for _, f := range []func() string{lib.Get, app.Get, app.Use} {
					if v := f(); v != last {
						if v < last { // "one" < "v000" < "v001"
							bad.Store(true)
						}
						last = v
					}
				}
			}
		})
	}
	defer wg.Wait()
	defer stop.Store(true)
	for i := range 15 {
		v := fmt.Sprintf("v%03d", i)
		apply(t, newSave(t).edit(libPkg, "Get", `"one"`, `"`+v+`"`).edit(appPkg, "Get").req)
		if got := []string{lib.Get(), app.Get(), app.Use()}; !slices.Equal(got, []string{v, v, v}) {
			t.Fatalf("patch %d: got %v", i, got)
		}
		time.Sleep(time.Millisecond)
	}
	if bad.Load() {
		t.Error("a goroutine ran old code after new")
	}
}

// The init of a new package runs before the redirect. If it uses code that the
// patch changes, it would keep what the old code says.
func TestApplyPackagesInit(t *testing.T) {
	back(t)
	// So that the program has them, and the type.
	if got := fmt.Sprintf("%s %d %T", app.Old(), app.Total(&lib.Thing{}), any(&lib.Thing{})); got != "lib one 1 *lib.Thing" {
		t.Fatalf("before: %q", got)
	}
	for _, tc := range []struct {
		name, value string
		restart     string
	}{
		{"nothing", `"fixed"`, ""},
		{"a patched function", "lib.Get()", ""}, // the new one: it is loaded with the package
		{"one that calls it", "lib.Unchanged()", libPkg + ".Unchanged"},
		{"a method", `fmt.Sprintf("%T", &lib.Thing{})`, libPkg + ".Thing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := "example.com/" + strings.ReplaceAll(tc.name, " ", "")
			s := newSave(t).edit(libPkg, "Get (*Thing).Add", `"one"`, `"two"`, "t.N += n;", "t.N += 2 * n;")
			obj := s.compile(pkg, "package fresh\n\nimport (\n\t\"fmt\"\n\n\t\""+libPkg+"\"\n)\n\nvar _ = fmt.Sprint(lib.Name)\n\nvar Value = func() string { return "+tc.value+" }()\n")
			s.edit(appPkg, "Get", `import "`, "import fresh \""+pkg+"\"\nimport \"", "return lib.Name", "return fresh.Value")
			s.req.Archives = append(s.req.Archives, proto.Archive{Path: obj, PkgPath: pkg})
			as, _ := exports()
			s.req.Archives = append(s.req.Archives, as...)
			before := app.Get()
			resp := Apply(s.req)
			if tc.restart != "" {
				if resp.OK || !resp.NeedsRestart || !strings.HasSuffix(resp.Error, ": "+tc.restart) {
					t.Errorf("got %+v, want a restart for %s", resp, tc.restart)
				}
				if got := app.Get(); got != before {
					t.Errorf("a refused patch: got %q, want %q", got, before)
				}
				return
			}
			want := map[string]string{"nothing": "fixed", "a patched function": "two"}[tc.name]
			if got := app.Get(); !resp.OK || !slices.Equal(resp.Inited, []string{pkg}) || got != want {
				t.Errorf("got %q, want %q: %+v", got, want, resp)
			}
		})
	}
}

// A package that a patch takes code from may have been compiled again since the
// program was linked. What the compiler numbers is the package's own then.
func TestApplyArchiveNumbers(t *testing.T) {
	back(t)
	if n := len(lib.List()); n != 2 { // the program has it, with its literal
		t.Fatal(n)
	}
	s := newSave(t).edit(libPkg, "", "// List refers", "func Newest() []any { return []any{\"x\", \"y\"} }\n\n// List refers",
		`Get() string { return Name }`, `Get() string { return fmt.Sprint(Name, Zero()) }

func Zero() []any { return []any{"zero", "z"} }`, "const Name", "import \"fmt\"\n\nconst Name")
	s.edit(appPkg, "Get", "return lib.Name", "return fmt.Sprint(lib.Newest(), lib.Zero())", "import \"", "import \"fmt\"\nimport \"")
	s.req.Archives = []proto.Archive{{Path: s.objects[libPkg], PkgPath: libPkg}}
	s.req.Packages = s.req.Packages[1:]
	apply(t, s.req)
	if got, want := app.Get(), "[x y] [zero z]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A package that a patch brought in is initialized once, also if a later one
// brings another package that imports it.
func TestApplyInitOnce(t *testing.T) {
	back(t)
	const env = "HOTGRAFT_TEST_ONCE"
	t.Setenv(env, "")
	as, err := exports()
	if err != nil {
		t.Fatal(err)
	}
	s := newSave(t)
	for i, name := range []string{"early", "late"} {
		src := "package " + name + "\n\nimport \"os\"\n\nfunc init() { os.Setenv(\"" + env + "\", os.Getenv(\"" + env + "\")+\" " + name + "\") }\n\nfunc Name() string { return \"" + name + "\" }\n"
		if name == "late" {
			src = strings.Replace(src, "import ", "import _ \"example.com/once/early\"\nimport ", 1)
		}
		s.compile("example.com/once/"+name, src)
		s.req.Packages = nil
		s.edit(libPkg, "").edit(appPkg, "Get", "import \"", "import \"example.com/once/"+name+"\"\nimport \"", "return lib.Name", "return lib.Name + "+name+".Name()")
		s.req.Archives = as
		for pkg, obj := range s.objects {
			if i == 1 && pkg == "example.com/once/late" {
				// Not in an archive, but as a package to patch. It makes no
				// difference: the program doesn't have it yet.
				s.req.Packages = append([]proto.Package{{Object: obj, PkgPath: pkg, Funcs: []string{pkg + ".Name"}}}, s.req.Packages...)
				continue
			}
			s.req.Archives = append(s.req.Archives, proto.Archive{Path: obj, PkgPath: pkg})
		}
		apply(t, s.req)
		if got := app.Get(); got != "one"+name {
			t.Errorf("got %q", got)
		}
	}
	if got := os.Getenv(env); got != " early late" {
		t.Errorf("the packages' init left %q, want \" early late\"", got)
	}
}

// The functions registered with reload.OnPatch are called once for all
// packages.
func TestApplyPackagesOnPatch(t *testing.T) {
	back(t)
	calls := make(chan []string, 10)
	defer reload.OnPatch(func(p reload.Patch) { calls <- append(p.Funcs, app.Get(), app.Use()) })()
	s := newSave(t).edit(libPkg, "Get", `"one"`, `"two"`).edit(appPkg, "Get")
	s.req.Patched = []string{appPkg + ".Get", libPkg + ".Get"}
	apply(t, s.req)
	if got, want := next(t, calls), []string{appPkg + ".Get", libPkg + ".Get", "two", "two"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	select {
	case again := <-calls:
		t.Errorf("called again: %q", again)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestFresh(t *testing.T) {
	f := fresh{
		funcs:    map[string]bool{"main.F": true, "main.(*T).M": true, "x.G[go.shape.int]": true},
		pkgs:     map[string]string{"a.b/c%2ed": "a.b/c.d", "main": "main"},
		archives: map[string]bool{"dep": true},
	}
	for name, want := range map[string]bool{
		"main.F": true, "main.F.func1": true, "main.F.func1.2": true, "main.F-range1": true, "main.F.stkobj": true,
		"main..stmp_1": true, "main..dict.H[int]": true, "main.(*T).M.func2": true, "x.G[go.shape.int].func1": true,
		"a.b/c%2ed..stmp_0": true, "main..inittask": false,
		"dep..stmp_0": true, "dep..inittask": false, "dep.F": false,
		"main.F2": false, "main.F-x": false, "main.G": false, "main.(*T).M2": false, "x.G[int]": false, "x..stmp_1": false,
		"a.b/c%2ed.F": false, "type:main.F": false, "domain..stmp_1": false, ".": false, "": false,
	} {
		if got := f.has(name); got != want {
			t.Errorf("%q: got %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{"type:map[string]int": false, "type:map[string]*a.b/c%2ed.T": true, "go:itab.dep.T,fmt.Stringer": false, "go:itab.*main.T,fmt.Stringer": true} {
		if got := f.in(name); got != want {
			t.Errorf("%q has to do with the patch: got %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"a.b/c%2ed.(*T).M": "a.b/c.d", "main..inittask": "main", "a.b/c%2ed/e.F": "", "a.b.F": "", "dep.F": "", "main": "",
	} {
		if got := f.owner(name); got != want {
			t.Errorf("%q is a symbol of %q, want %q", name, got, want)
		}
	}
}

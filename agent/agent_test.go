// These tests load code into the test binary itself, so it must be built the
// way hgo builds a program (-s=false because go test drops the symbol table):
//
//	go test -gcflags=all=-l "-ldflags=-checklinkname=0 -s=false" ./agent
//
// or with '-gcflags=all=-N -l', as hgo run -debug does.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/archives"
	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

const progPkg = "github.com/hamdiwanis/hotgraft/internal/testprog"

func TestMain(m *testing.M) {
	code := m.Run()
	_ = os.Remove(proto.SocketPath(os.Getpid())) // init listens
	_ = os.RemoveAll(objects())
	os.Exit(code)
}

// exports lists the archives of testprog's dependencies and of packages that
// patches import.
var exports = sync.OnceValues(func() ([]proto.Archive, error) {
	dir, err := filepath.Abs(".")
	if err != nil {
		return nil, err
	}
	files, err := archives.Go{Cmd: "go"}.Linked(dir, []string{progPkg, "encoding/base32", "strings"})
	if err != nil {
		return nil, err
	}
	var as []proto.Archive
	for pkg, file := range files {
		if pkg != progPkg {
			as = append(as, proto.Archive{Path: file, PkgPath: pkg})
		}
	}
	return as, nil
})

// compileArgs returns the go command's arguments to compile a patch with the
// flags that this program was compiled with, as hgo does.
func compileArgs(args ...string) []string {
	flags := []string{"tool", "compile", "-l"}
	if info, ok := debug.ReadBuildInfo(); ok && slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool {
		return s.Key == "-gcflags" && strings.Contains(s.Value, "-N")
	}) {
		flags = append(flags, "-N")
	}
	return append(flags, args...)
}

// request compiles testprog with the replacements (old, new, ...) and returns
// a request to patch funcs, named without the package.
func request(t *testing.T, funcs string, edits ...string) proto.Request {
	t.Helper()
	req := proto.Request{Object: compile(t, edited(t, edits...)), PkgPath: progPkg}
	for f := range strings.FieldsSeq(funcs) {
		req.Funcs = append(req.Funcs, progPkg+"."+f)
	}
	return req
}

// edited returns the source of testprog with the replacements.
func edited(t *testing.T, edits ...string) string {
	t.Helper()
	b, err := os.ReadFile("../internal/testprog/testprog.go")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for i := 0; i < len(edits); i += 2 {
		if n := strings.Count(src, edits[i]); n != 1 {
			t.Fatalf("%q is in testprog.go %d times, want 1", edits[i], n)
		}
		src = strings.Replace(src, edits[i], edits[i+1], 1)
	}
	return src
}

// compile returns the object of a source for testprog.
func compile(t *testing.T, src string) string {
	t.Helper()
	obj, _, _ := compileWith(t, src)
	return obj
}

// compileWith does so with more flags, and also returns the file's path and
// what the compiler says.
func compileWith(t *testing.T, src string, flags ...string) (obj, file, output string) {
	t.Helper()
	as, err := exports()
	if err != nil {
		t.Fatal(err)
	}
	var cfg strings.Builder
	for _, a := range as {
		fmt.Fprintf(&cfg, "packagefile %s=%s\n", a.PkgPath, a.Path)
	}
	dir := t.TempDir()
	file, obj = filepath.Join(dir, "testprog.go"), filepath.Join(dir, "testprog.o")
	cfgFile := filepath.Join(dir, "importcfg")
	if err := errors.Join(os.WriteFile(file, []byte(src), 0o600), os.WriteFile(cfgFile, []byte(cfg.String()), 0o600)); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", append(compileArgs(append(flags, "-p", progPkg, "-importcfg", cfgFile, "-o", obj)...), file)...).CombinedOutput()
	if err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}
	return obj, file, string(out)
}

func apply(t *testing.T, req proto.Request) {
	t.Helper()
	if resp := Apply(req); !resp.OK {
		t.Fatalf("patch failed: %s\n%s", resp.Error, strings.Join(resp.Steps, "\n"))
	}
}

// patch applies an edit, and the original code again when the test ends.
func patch(t *testing.T, funcs string, edits ...string) {
	t.Helper()
	apply(t, request(t, funcs, edits...))
	t.Cleanup(func() { apply(t, request(t, funcs)) })
}

func TestApply(t *testing.T) {
	where := func() string {
		name, _ := testprog.Where()
		return name
	}
	for _, tc := range []struct {
		name, funcs   string
		old, new      string
		call          func() any
		before, after any
	}{
		{"string", "Greet", `"hello "`, `"goodbye "`,
			func() any { return testprog.Greet("x") }, "hello x", "goodbye x"},
		{"method", "(*Box).Get", "return b.n", "return b.n * 2",
			func() any { return testprog.NewBox(4).Get() }, 4, 8},
		{"method through an interface", "Square.Area", "return s.Side * s.Side", "return s.Side * 10",
			func() any { return testprog.Area(testprog.Square{Side: 3}) }, 9.0, 30.0},
		{"type switch", "Kind", `"integer"`, `"number"`,
			func() any {
				return testprog.Kind(1) + testprog.Kind("s") + testprog.Kind(testprog.Square{Side: 2}) + testprog.Kind(nil)
			},
			"integerstring sshape 4other", "numberstring sshape 4other"},
		{"error type", "Code", "return f.Code", "return f.Code + 100",
			func() any { return testprog.Code(fmt.Errorf("wrap: %w", &testprog.Failure{Code: 7})) }, 7, 107},
		{"jump table", "Day", `"fri"`, `"friday"`,
			func() any { return testprog.Day(5) + testprog.Day(8) + testprog.Day(9) }, "frimon again?", "fridaymon again?"},
		{"generic body", "SumInts Sum[go.shape.int]", "s += x", "s += x * 2",
			func() any { return testprog.SumInts(1, 2, 3) }, 6, 12},
		{"panic", "risky", `"risky "`, `"daring "`,
			func() any { return testprog.Safe(1) + testprog.Safe(0) }, "recovered risky 10", "recovered daring 10"},
		{"nil dereference", "risky", `panic(fmt.Sprint("risky ", n))`, "var b *Box; return b.n",
			func() any { return withRoom(func() any { return testprog.Safe(5) }) }, "recovered risky 5", "recovered runtime error: invalid memory address or nil pointer dereference"},
		{"recover", "Safe Safe.func1", `"recovered "`, `"saved "`,
			func() any { return testprog.Safe(2) }, "recovered risky 2", "saved risky 2"},
		{"defers in a loop", "Order Order.func1", `"v1 "`, `"v2 "`,
			func() any { return testprog.Order() }, "v1 210", "v2 210"},
		{"recover, defer in a loop", "SafeLoop SafeLoop.func1", `"loop "`, `"LOOP "`,
			func() any { return testprog.SafeLoop() }, "loop risky 3", "LOOP risky 3"},
		{"recover, many returns", "SafeReturns SafeReturns.func1", `"returns "`, `"RETURNS "`,
			func() any { return testprog.SafeReturns() }, "returns risky 4", "RETURNS risky 4"},
		{"names", "Where", "pc, _, line, _ := runtime.Caller(0)", "pc, _, line, _ := runtime.Caller(0)\n\tline += 0",
			func() any { return where() }, progPkg + ".Where", progPkg + ".Where"},
		{"stack growth", "Deep", "return p.n + 1", "return p.n + 2",
			func() any {
				res := make(chan int)
				go func() { res <- testprog.Deep(2000, testprog.NewBox(1)) }()
				return <-res
			}, 2, 3},
		{"new function", "Greet", `return "hello " + name }`, "return extra(name) }\n\nfunc extra(s string) string { return s + \" extra\" }",
			func() any { return testprog.Greet("x") }, "hello x", "x extra"},
		{"new variable", "Greet", `return "hello " + name }`, "greeted++; return fmt.Sprint(min(greeted, 6)) }\n\nvar greeted = 5",
			func() any { return testprog.Greet("x") }, "hello x", "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.call(); got != tc.before {
				t.Fatalf("before: %v, want %v", got, tc.before)
			}
			t.Cleanup(func() {
				if got := tc.call(); got != tc.before {
					t.Errorf("after patching the original back: %v, want %v", got, tc.before)
				}
			})
			patch(t, tc.funcs, tc.old, tc.new)
			for range 3 {
				if got := tc.call(); got != tc.after {
					t.Fatalf("after: %v, want %v", got, tc.after)
				}
				runtime.GC()
			}
		})
	}
}

// withRoom calls f with more than 16 KB left on the goroutine's stack. That is
// for a fault, which Windows describes on that stack: with the registers of a
// processor that has AMX it writes 12 KB, and Go keeps only 4 free. In a small
// goroutine that ends any program (go.dev/issue/81238).
func withRoom(f func() any) any {
	var room [32 << 10]byte // makes the stack grow to 64 KB
	res := f()
	runtime.KeepAlive(&room)
	return res
}

// After a recovered panic the runtime jumps to the function's deferreturn
// call, whose place the linker records (cmd/link's computeDeferReturn). The
// loader has to record the same one, for every kind of defer and for functions
// without any.
func TestDeferReturn(t *testing.T) {
	const funcs = "Safe SafeLoop SafeReturns Order Greet"
	apply(t, request(t, funcs))
	deferReturn := func(pc uintptr) uint32 {
		f := runtime.FuncForPC(pc)
		if f == nil || f.Entry() != pc {
			t.Fatalf("no function at %#x", pc)
		}
		// A runtime.Func of a function's entry is its runtime._func: entryOff,
		// nameOff, args, deferreturn.
		return (*[4]uint32)(unsafe.Pointer(f))[3]
	}
	for f := range strings.FieldsSeq(funcs) {
		name := progPkg + "." + f
		copies := loadedFuncs[name]
		got, want := deferReturn(copies[len(copies)-1]), deferReturn(hostSyms[name])
		if got != want || (want == 0) != (f == "Greet") {
			t.Errorf("%s: the call is at +%#x, and at +%#x as linked", f, got, want)
		}
	}
}

// State stays: a patch uses the program's variables, not its own.
func TestApplyState(t *testing.T) {
	n := testprog.Count()
	patch(t, "Count", "calls++;", "calls += 10;")
	if got := testprog.Count(); got != n+10 {
		t.Errorf("got %d, want %d", got, n+10)
	}
}

// The compiler leaves a type's functions to compare and hash values out of a
// package that only allocates them (weak definitions, from Go 1.28). A later
// patch may need them, and whatever knows the type has to agree on which it is.
func TestApplyWeakType(t *testing.T) {
	const body = `return "none" }`
	fixed := func() (s string) {
		defer func() {
			if r := recover(); r != nil {
				s = fmt.Sprint("panic: ", r)
			}
		}()
		return testprog.Fixed(7)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"allocate", `fixed = []int16{n, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}; return "allocated" }`, "allocated"},
		{"compare", `x, y := any([11]int16{n}), any([11]int16{n}); fixed = map[any]string{x: "found"}; return fmt.Sprint(x == y) }`, "true"},
		{"allocate again", `if len([]int16{n, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) != 11 { fixed = nil }; return "allocated" }`, "allocated"},
		{"know the type", `m := fixed.(map[any]string)
			for k := range m {
				switch k.(type) {
				case [11]int16:
					return m[[11]int16{n}]
				}
			}
			return "another type" }`, "found"},
	} {
		apply(t, request(t, "Fixed", body, tc.body))
		if got := fixed(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
		runtime.GC()
	}
	apply(t, request(t, "Fixed"))
}

// When a patch and a package it brings in both define a type, the definition
// that is not weak counts.
func TestWeakTypeInTwoPackages(t *testing.T) {
	dir := t.TempDir()
	compile := func(pkg, src string, args ...string) string {
		file, obj := filepath.Join(dir, pkg+".go"), filepath.Join(dir, pkg+".o")
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("go", append(compileArgs(append([]string{"-p", pkg, "-o", obj}, args...)...), file)...).CombinedOutput(); err != nil {
			t.Fatalf("compile: %v\n%s", err, out)
		}
		return obj
	}
	dep := compile("dep", "package dep\n\nvar X any\n\nfunc F(n int16) bool { return any([11]int16{n}) == X }\n")
	cfg := filepath.Join(dir, "importcfg")
	if err := os.WriteFile(cfg, []byte("packagefile dep="+dep+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := compile("app", "package app\n\nimport \"dep\"\n\nvar S []int16\n\nfunc F(n int16) bool { S = []int16{n, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}; return dep.F(n) }\n", "-importcfg", cfg)
	for range 50 { // the packages are read in random order
		linker, _, err := goloader.ReadObjFuncs(app, "app", []string{"app.F"}, map[string]uintptr{}, [][2]string{{dep, "dep"}}, nil, nil, false, goloader.Made{})
		if err != nil {
			t.Fatal(err)
		}
		if sym := linker.SymMap["type:[11]int16"]; sym == nil || sym.Weak {
			t.Fatalf("type:[11]int16 is %+v, want the definition of package dep", sym)
		}
	}
}

// A patch can use a package that the program has never had. The agent names
// what it lacks, and loads and initializes the package when it gets it.
func TestApplyNewPackage(t *testing.T) {
	req := request(t, "Encode", `"errors"`, "\"encoding/base32\"\n\t\"errors\"", `"plain " + s`, "base32.StdEncoding.EncodeToString([]byte(s))")
	if _, ok := loadedFuncs["encoding/base32.(*Encoding).EncodeToString"]; !ok {
		resp := Apply(req)
		if resp.OK || len(resp.Unresolved) == 0 || !strings.Contains(strings.Join(resp.Unresolved, " "), "encoding/base32.") {
			t.Fatalf("without the archive: %+v", resp)
		}
		if got := testprog.Encode("hi"); got != "plain hi" {
			t.Fatalf("after a failed patch: %q", got)
		}
	}
	as, err := exports()
	if err != nil {
		t.Fatal(err)
	}
	req.Archives = as
	apply(t, req)
	t.Cleanup(func() { apply(t, request(t, "Encode")) })
	if got := testprog.Encode("hi"); got != "NBUQ====" {
		t.Errorf("got %q, want NBUQ====", got)
	}
}

// embeds has unexported methods of its own package and of another.
type embeds struct{ reflect.Type }

func (*embeds) own()    {}
func (*embeds) Public() {}

// hgo compares these names with those in objects (internal/diff.Methods).
func TestFind(t *testing.T) {
	var x any = &embeds{}
	x.(interface{ own() }).own()
	testprog.Code(&testprog.Failure{})
	const self = "github.com/hamdiwanis/hotgraft/agent"
	resp := Apply(proto.Request{Find: []string{"type:*" + self + ".embeds", "type:*" + progPkg + ".Failure", "type:*nothing.T", progPkg + ".Greet", progPkg + ".nothing"}})
	if !resp.OK || len(resp.Found) != 3 {
		t.Fatalf("got %+v", resp)
	}
	if _, ok := resp.Found[progPkg+".Greet"]; !ok {
		t.Errorf("did not find Greet: %v", resp.Found)
	}
	if got := resp.Found["type:*"+progPkg+".Failure"]; !slices.Equal(got, []string{"Error"}) {
		t.Errorf("*Failure has the methods %v, want Error", got)
	}
	got := resp.Found["type:*"+self+".embeds"]
	for _, want := range []string{"Public", "Kind", self + ".own", "reflect.common"} {
		if !slices.Contains(got, want) {
			t.Errorf("*embeds has the methods %v, want %s among them", got, want)
		}
	}
}

// A package imported as _ is there for what its init does. Nothing in the
// patch refers to it, and here the patch has no functions at all.
func TestApplyInit(t *testing.T) {
	const env = "HOTGRAFT_TEST_INIT"
	t.Setenv(env, "")
	as, err := exports()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var cfg strings.Builder
	for _, a := range as {
		fmt.Fprintf(&cfg, "packagefile %s=%s\n", a.PkgPath, a.Path)
	}
	// plugin imports driver, and both add to a variable of the program's.
	for _, name := range []string{"driver", "plugin"} {
		src := "package " + name + "\n\nimport \"os\"\n\nfunc init() { os.Setenv(\"" + env + "\", os.Getenv(\"" + env + "\")+\" " + name + "\") }\n"
		if name == "plugin" {
			src = strings.Replace(src, "import \"os\"", "import (\n\t\"os\"\n\n\t_ \"example.com/a.b/driver\"\n)", 1)
		}
		pkg, file, cfgFile := "example.com/a.b/"+name, filepath.Join(dir, name+".go"), filepath.Join(dir, name+".cfg")
		archive := proto.Archive{Path: filepath.Join(dir, name+".a"), PkgPath: pkg}
		if err := errors.Join(os.WriteFile(file, []byte(src), 0o600), os.WriteFile(cfgFile, []byte(cfg.String()), 0o600)); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("go", "tool", "compile", "-l", "-p", pkg, "-importcfg", cfgFile, "-o", archive.Path, file).CombinedOutput(); err != nil {
			t.Fatalf("compile: %v\n%s", err, out)
		}
		fmt.Fprintf(&cfg, "packagefile %s=%s\n", pkg, archive.Path)
		as = append(as, archive)
	}

	req := request(t, "")
	req.Init = []string{"os", "example.com/a.b/plugin"} // the program has os
	if resp := Apply(req); resp.OK || !slices.Equal(resp.Unresolved, []string{"example.com/a.b/plugin..inittask"}) {
		t.Fatalf("without the archive: %+v", resp)
	}
	req.Archives = as
	for _, want := range []int{2, 0} { // once only
		resp := Apply(req)
		if !resp.OK || len(resp.Inited) != want {
			t.Fatalf("initialized %v, want %d packages: %s\n%s", resp.Inited, want, resp.Error, strings.Join(resp.Steps, "\n"))
		}
		if got := os.Getenv(env); got != " driver plugin" {
			t.Fatalf("the packages' init left %q, want \" driver plugin\"", got)
		}
	}
}

// A map that nothing used when the program was linked is not in it, and
// neither is the code that fills it.
func TestApplyLeftOutMap(t *testing.T) {
	resp := Apply(request(t, "Greet", `"hello " + name`, "fmt.Sprint(name, len(Squares), Squares[7])"))
	if resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, "uses a map the program was linked without: "+progPkg+".Squares") {
		t.Fatalf("got %+v, want a restart", resp)
	}
	if got := testprog.Greet("x"); got != "hello x" {
		t.Errorf("after a refused patch: %q", got)
	}
}

// The same with a variable that points to something init has a part in: the
// patch would bring a Config of its own, without the port.
func TestApplyLeftOutVar(t *testing.T) {
	resp := Apply(request(t, "Greet", `"hello " + name`, "fmt.Sprint(name, Server.Name, Server.Port)"))
	if resp.OK || !resp.NeedsRestart || resp.Error != "uses a variable the program was linked without: "+progPkg+".Server" {
		t.Fatalf("got %+v, want a restart", resp)
	}
	if got := testprog.Greet("x"); got != "hello x" {
		t.Errorf("after a refused patch: %q", got)
	}
}

// Closures are named by position. One that already exists must run its own new
// code after another was put before it, and after later patches too.
func TestApplyClosures(t *testing.T) {
	const body = `return func() string { return name + " one" }`
	in := func(new string) []string {
		return []string{"func Make(name string) func() string {\n\t" + body, "func Make(name string) func() string {\n\t" + new}
	}
	name := func(n string) string { return progPkg + ".Make." + n }
	old := testprog.Make("a")

	req := request(t, "Make Make.func1 Make.func2", in(`first := func() string { return "first" }; name += first(); return func() string { return name + " two" }`)...)
	req.Closures = map[string]string{name("func1"): name("func2")}
	apply(t, req)
	mid := testprog.Make("b")
	if o, m := old(), mid(); o != "a two" || m != "bfirst two" {
		t.Fatalf("after another closure was put before it: %q and %q, want %q and %q", o, m, "a two", "bfirst two")
	}

	apply(t, request(t, "Make.func2", in(`first := func() string { return "first" }; name += first(); return func() string { return name + " three" }`)...))
	if o, m := old(), mid(); o != "a three" || m != "bfirst three" {
		t.Fatalf("after the next patch: %q and %q, want %q and %q", o, m, "a three", "bfirst three")
	}

	// And back.
	req = request(t, "Make Make.func1")
	req.Closures = map[string]string{name("func1"): "", name("func2"): name("func1")}
	apply(t, req)
	if o, m, n := old(), mid(), testprog.Make("c")(); o != "a one" || m != "bfirst one" || n != "c one" {
		t.Fatalf("after the other closure was removed: %q, %q and %q", o, m, n)
	}
}

// A closure whose captured variables changed keeps its old code, also when a
// later patch changes the one that has its name now.
func TestApplyClosureCaptures(t *testing.T) {
	const head = "func Lost(name string) func() string {\n\t"
	const body = `return func() string { return name + " one" }`
	old := testprog.Lost("a")
	want := old()
	for i, new := range []string{
		`n, m := len(name), 40; return func() string { return fmt.Sprint(n + m) }`,
		`n, m := len(name), 40; return func() string { return fmt.Sprint(n + m + 100) }`,
	} {
		req := request(t, "Lost Lost.func1", head+body, head+new)
		if i == 0 {
			req.Closures = map[string]string{progPkg + ".Lost.func1": ""}
		}
		apply(t, req)
		if got := old(); got != want {
			t.Fatalf("patch %d: the old closure returns %q, want %q", i+1, got, want)
		}
		if got, want := testprog.Lost("abc")(), fmt.Sprint(43+100*i); got != want {
			t.Fatalf("patch %d: a new closure returns %q, want %q", i+1, got, want)
		}
	}
	req := request(t, "Lost Lost.func1")
	req.Closures = map[string]string{progPkg + ".Lost.func1": ""}
	apply(t, req)
}

func TestApplyErrors(t *testing.T) {
	req := request(t, "Greet")
	req.Funcs = append(req.Funcs, progPkg+".Count", progPkg+".Missing")
	hostSyms[progPkg+".Missing"] = hostSyms[progPkg+".Greet"]
	defer delete(hostSyms, progPkg+".Missing")
	if resp := Apply(req); resp.OK {
		t.Error("a request for a function that the object lacks succeeded")
	}
	req = request(t, "Greet")
	req.Object += ".gone"
	if resp := Apply(req); resp.OK || resp.Error == "" {
		t.Errorf("without an object: %+v", resp)
	}
	// Nothing the program has: fine, and nothing to load.
	req = request(t, "Greet", `return "hello " + name }`, "return \"hello \" + name }\n\nfunc unused() {}")
	req.Funcs = []string{progPkg + ".unused"}
	n := len(modules)
	if resp := Apply(req); !resp.OK || len(modules) != n {
		t.Errorf("only a function that nothing uses: %+v, %d modules loaded", resp, len(modules)-n)
	}
	if got := testprog.Greet("x"); got != "hello x" {
		t.Errorf("after the failures: %q", got)
	}
}

// Patching a function that goroutines call all the time: every call runs one
// version or the other, with its argument.
func TestApplyBusy(t *testing.T) {
	var stop atomic.Bool
	var bad atomic.Int64
	var wg sync.WaitGroup
	b := testprog.NewBox(40)
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
		wg.Go(func() {
			for !stop.Load() {
				for range 1000 {
					if r := testprog.Busy(b); r != 2 && r != 41 {
						bad.Store(int64(r))
					}
				}
			}
		})
	}
	defer wg.Wait()
	defer stop.Store(true)
	var n uint64
	for i := range 10 {
		req := request(t, "Busy", "return leaf() + 1", "return leaf() + b.n")
		before := stops()
		apply(t, req)
		if i > 0 {
			n += stops() - before
		}
		if r := testprog.Busy(b); r != 41 {
			t.Fatalf("patch %d: got %d, want 41", i, r)
		}
		apply(t, request(t, "Busy"))
		if r := bad.Load(); r != 0 {
			t.Fatalf("patch %d: a call returned %d, want 2 or 41", i, r)
		}
	}
	// There is no waiting for a moment at which no goroutine is about to begin
	// the version of an earlier patch: goroutines are led around that.
	t.Logf("%d stops of the world", n)
	if n > 100 {
		t.Errorf("9 patches stopped the world %d times", n)
	}
}

// The jump in a small function that was loaded has INT3 where an instruction
// started, like that in one of the program itself (trampoline/hide_amd64.go).
func TestApplySmall(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the jump is one instruction")
	}
	const name = progPkg + ".(*Box).Get"
	n := len(loadedFuncs[name])
	patch(t, "(*Box).Get", "return b.n }", "return b.n /* the same: MOVQ (AX), AX and RET */ }")
	apply(t, request(t, "(*Box).Get", "return b.n }", "return b.n + 1 }"))
	if r := testprog.NewBox(40).Get(); r != 41 {
		t.Errorf("got %d, want 41", r)
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(loadedFuncs[name][n])), 8)
	if jmp, ret := b[0], b[3]; jmp != 0xE9 || ret != 0xCC {
		t.Errorf("% x in the first patch, want a jump with cc where the RET was", b)
	}
}

// stops is how often the world was stopped so far, but not for the garbage
// collector.
func stops() (n uint64) {
	s := []metrics.Sample{{Name: "/sched/pauses/total/other:seconds"}}
	metrics.Read(s)
	for _, c := range s[0].Value.Float64Histogram().Counts {
		n += c
	}
	return n
}

// Every copy of a function that earlier patches loaded is redirected, all in one
// stop of the world: with one stop each, patches took longer and longer.
func TestApplyStops(t *testing.T) {
	const copies = 30
	req := request(t, "Greet")
	var before uint64
	for range copies {
		before = stops()
		apply(t, req)
	}
	n := len(loadedFuncs[progPkg+".Greet"])
	if got := stops() - before; n < copies || got > 5 {
		t.Errorf("a patch that redirects %d copies stopped the world %d times", n, got)
	}
}

// A patch meant for another program with this process id, the one before an
// exec, is refused.
func TestInstance(t *testing.T) {
	req := request(t, "Greet", `"hello "`, `"goodbye "`)
	req.Instance = "another"
	resp := Apply(req)
	if resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, "exec") || resp.Instance == "" || resp.Instance == req.Instance {
		t.Errorf("a patch for another program: %+v", resp)
	}
	if got := testprog.Greet("x"); got != "hello x" {
		t.Errorf("it was applied: %q", got)
	}
	req.Instance = resp.Instance
	apply(t, req)
	t.Cleanup(func() { apply(t, request(t, "Greet")) })
	if got := testprog.Greet("x"); got != "goodbye x" {
		t.Errorf("a patch for this one: %q", got)
	}
}

// flakyListener fails to accept a few times, as when the program has no free
// file descriptors.
type flakyListener struct {
	net.Listener
	failures atomic.Int32
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if l.failures.Add(-1) >= 0 {
		return nil, &net.OpError{Op: "accept", Net: "unix", Err: syscall.EMFILE}
	}
	return l.Listener.Accept()
}

// The agent goes on listening after an error, until the listener is closed.
func TestServeErrors(t *testing.T) {
	dir, err := os.MkdirTemp("", "hg") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	flaky := &flakyListener{Listener: ln}
	flaky.failures.Store(5)
	served := make(chan bool)
	go func() { proto.Serve(flaky, Apply); close(served) }()

	c, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	var resp proto.Response
	if err := errors.Join(json.NewEncoder(c).Encode(proto.Request{}), json.NewDecoder(c).Decode(&resp)); err != nil || !resp.OK {
		t.Errorf("no answer after errors: %v %+v", err, resp)
	}
	ln.Close()
	select {
	case <-served:
	case <-time.After(30 * time.Second):
		t.Error("Serve did not return when the listener was closed")
	}
}

func TestRenumber(t *testing.T) {
	saveSyms, saveFuncs, saveMoved := hostSyms, loadedFuncs, moved
	defer func() { hostSyms, loadedFuncs, moved = saveSyms, saveFuncs, saveMoved }()
	hostSyms = map[string]uintptr{"F.func1": 1, "F.func2": 2}
	loadedFuncs, moved = map[string][]uintptr{"F.func2": {20}}, map[string]bool{}

	// A closure inserted first: 1 is now 2, 2 is now 3.
	funcs, away := renumber(map[string]string{"F.func1": "F.func2", "F.func2": "F.func3"})
	if fmt.Sprint(funcs) != "map[F.func2:[1] F.func3:[2 20]]" || !away["F.func1"] || !away["F.func2"] {
		t.Errorf("inserted: %v %v", funcs, away)
	}
	if len(moved) != 0 || len(loadedFuncs) != 1 {
		t.Errorf("renumber changed the state: %v %v", loadedFuncs, moved)
	}
	// Then removed again: the binary's own entries are found under the new
	// names, not under the ones they were linked with.
	loadedFuncs, moved = funcs, away
	funcs, _ = renumber(map[string]string{"F.func1": "", "F.func2": "F.func1", "F.func3": "F.func2"})
	if fmt.Sprint(funcs) != "map[F.func1:[1] F.func2:[2 20]]" {
		t.Errorf("removed: %v", funcs)
	}
	// Of a function that nothing uses, the program has neither closure.
	funcs, _ = renumber(map[string]string{"G.func1": "", "G.func2": "G.func1"})
	if _, ok := funcs["G.func1"]; ok {
		t.Errorf("not in the program: %v", funcs)
	}
}

package diff

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// ownPackage compiles one of a program's packages. Users are the packages that
// import it.
func ownPackage(t *testing.T, dir, path, src string, users ...string) Own {
	t.Helper()
	name := filepath.Base(path)
	file := compilePkg(t, dir, name, path, src).File
	return Own{Path: path, Object: file, Users: users,
		Links: func() (*Links, error) {
			return ReadLinks(file, path, []string{"main", "example.com/lib", "example.com/cgo"})
		},
		Source: func(name string) string { return filepath.Join(dir, name) },
	}
}

// in returns where a goroutine is that called to in from: the call number n.
func in(t *testing.T, own Own, from, to string, n int) proto.Frame {
	t.Helper()
	l, err := own.Links()
	if err != nil {
		t.Fatal(err)
	}
	var at []int
	for _, c := range l.calls[to] {
		if c.from == from {
			at = append(at, c.at)
		}
	}
	slices.Sort(at)
	if n >= len(at) {
		t.Fatalf("%s calls %s %d times, not %d", from, to, len(at), n+1)
	}
	return proto.Frame{Func: from, Offset: at[n] + 3} // the last byte of the call
}

const startupOnlySrc = `package main

import (
	"fmt"
	"sync"
	_ "unsafe"
)

//go:linkname fromLib example.com/lib.F
func fromLib()

var value = inValue()

func inValue() int { return 1 }

func init() { inInit() }

func inInit() {}

type T struct{ n int }

func (t *T) setup()     { t.n++ }
func (t *T) Setup()     { t.n++ }
func (t *T) inPackage() { t.n++ }
func (t *T) asValue()   { t.n++ }

type Handler struct{ s Store }

func (h *Handler) Serve()    { serve() }
func (h *Handler) routes()   { h.s.open(); h.s.Open() }
func (h *Handler) Exported() {}
func (h *Handler) reload()   {}

// Store is a part of a value in an interface.
type Store struct{ n int }

func (s *Store) Open() { s.n++ }
func (s *Store) open() { s.n++ }

// Boxed gets into an interface in generic code.
type Boxed struct{ n int }

func (b *Boxed) Open() { b.n++ }

var boxed any

func box[P any](p P) { boxed = p }

// Part is embedded in a type without a name.
type Part struct{ n int }

func (p *Part) open() { p.n++ }

type server interface{ Serve() }

func reload(h any) {
	if r, ok := h.(interface{ reload() }); ok {
		r.reload()
	}
}

func serve() { both() }

func routes(h *Handler) { h.routes(); nested(); both() }

func nested() {}

func both() {}

func unused() {}

func step() {}

func each(int) {}

func work() { inWork() }

func inWork() {}

func direct(int) {}

func cleanup() {}

func inClosure() {}

func atOnce() {}

func onPatch(func()) {}

func newRouter() { nestedAgain() }

func nestedAgain() {}

func lazy() {}

func twice[P any](p P) { inGeneric() }

func inGeneric() {}

func fact(n int) int {
	if n == 0 {
		return 1
	}
	return n * fact(n-1)
}

func shutdown() {}

var once sync.Once

func wait() {}

func listen(any, func()) {}

func handler() { inHandler() }

func inHandler() {}

func setAt() func() { return func() { inReturned() } }

func inReturned() {}

func try() error { return nil }

func run(h *Handler) error {
	each(1)
	wait()
	afterWait()
	return nil
}

func afterWait() {}

func main() {
	defer cleanup()
	t, h := &T{}, &Handler{}
	t.setup()
	t.Setup()
	f := t.asValue
	f()
	routes(h)
	h.Exported()
	h.reload()
	var s server = h
	s.Serve()
	reload(h)
	b := &Boxed{}
	b.Open()
	box(b)
	p := &Part{}
	p.open()
	boxed = struct{ *Part }{p}
	fmt.Println(t.n)
	go work()
	go direct(1)
	func() { atOnce() }()
	onPatch(func() { newRouter() })
	newRouter()
	once.Do(lazy)
	twice(1)
	fact(3)
	setAt()()
	fromLib()
	for i := range 3 {
		each(i)
	}
	if err := try(); err != nil {
		println(err.Error())
	}
	listen(h, handler)
	for {
		if err := run(h); err != nil {
			break
		}
		step()
	}
	shutdown()
}
`

const startupLibSrc = `package lib

type Early struct{ n int }

func (e *Early) Load() { e.n = 1 }

func F() { inLib(); new(Early).Load() }

func inLib() {}

func G() {}
`

// TestStartupOnly has a function for each way that leads to one again, or not.
func TestStartupOnly(t *testing.T) {
	dir := t.TempDir()
	prog := ownPackage(t, dir, "main", startupOnlySrc)
	lib := ownPackage(t, dir, "example.com/lib", startupLibSrc, "main")
	var all []string // the functions, without what the compiler makes for them
	for _, own := range []Own{prog, lib} {
		syms, err := readSymbols(own.Object, own.Path)
		if err != nil {
			t.Fatal(err)
		}
		for name, s := range syms {
			if s.Func != nil && ownerOf(name, []string{"main", "example.com/lib"}) != "" && !strings.Contains(name, ".func") && !strings.Contains(name, "wrap") {
				all = append(all, name)
			}
		}
	}
	check := func(what string, pkgs []Own, past *Past, frames []proto.Frame, want ...string) {
		t.Helper()
		got, err := StartupOnly(all, pkgs, past, frames)
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range got {
			got[i] = strings.TrimPrefix(strings.TrimPrefix(f, "main."), "example.com/")
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", what, got, want)
		}
	}
	pkgs := []Own{prog, lib}

	// main is in run, in the loop at its end. T gets into no interface.
	atRun := in(t, prog, "main.main", "main.run", 0)
	atWait := []proto.Frame{in(t, prog, "main.run", "main.wait", 0), atRun}
	early := []string{"inValue", "inInit", "(*T).setup", "(*T).Setup", "routes", "nested", "(*Handler).routes", "(*Store).open",
		"atOnce", "onPatch", "twice[go.shape.int]", "inGeneric", "fact", "setAt", "reload", "box[go.shape.*uint8]", "try", "listen", "lib.F", "lib.inLib", "lib.(*Early).Load"}
	check("in the loop", pkgs, newPast(), atWait, early...)

	// Now it is before that, and what comes after can still come.
	check("in try", pkgs, newPast(), []proto.Frame{in(t, prog, "main.main", "main.try", 0)}, slices.DeleteFunc(slices.Clone(early), func(f string) bool { return f == "listen" })...)
	check("in the first call", pkgs, newPast(), []proto.Frame{in(t, prog, "main.main", "main.(*T).setup", 0)}, "inValue", "inInit", "(*T).setup")
	check("after the loop", pkgs, newPast(), []proto.Frame{in(t, prog, "main.main", "main.shutdown", 0)}, append(slices.Clone(early), "run", "wait", "afterWait", "each", "step", "shutdown")...)

	// The code around main's position is not the one that is compared.
	old := slices.Clone(atWait)
	old[1].Old = true
	check("an old main", pkgs, newPast(), old, "inValue", "inInit")
	check("no main", pkgs, newPast(), atWait[:1])
	check("nothing known", pkgs, newPast(), nil)

	// Earlier code can still run.
	past := newPast()
	past.Values["main.fact"] = true
	past.Values["main.gone"] = true
	past.Calls["main.gone"] = map[string]bool{"main.nested": true}
	past.Calls["main.routes"] = map[string]bool{"example.com/lib.inLib": true}
	check("earlier code", pkgs, past, atWait, slices.DeleteFunc(slices.Clone(early), func(f string) bool { return f == "nested" || f == "fact" })...)

	past = newPast()
	past.Calls["main.run"] = map[string]bool{"main.nested": true}
	check("an earlier version that is over", pkgs, past, atWait, early...)
	old = slices.Clone(atWait)
	old[0].Old = true
	check("an earlier version that runs", pkgs, past, old, slices.DeleteFunc(slices.Clone(early), func(f string) bool { return f == "nested" })...)

	// So can code that hgo can't look into, or that is in another package.
	hidden := lib
	hidden.Hidden = true
	inMain := slices.DeleteFunc(slices.Clone(early), func(f string) bool { return strings.HasPrefix(f, "lib.") })
	check("cgo", []Own{prog, hidden}, newPast(), atWait, inMain...)
	user := ownPackage(t, dir, "example.com/cgo", "package cgo\n\nimport _ \"unsafe\"\n\n//go:linkname inLib example.com/lib.inLib\nfunc inLib()\n\nvar V = inLib\n")
	lib.Users = append(lib.Users, "example.com/cgo")
	links := &Links{calls: map[string][]site{"main.asm": {{"main.init.0", 1}, {"main.asm.abi0", 1}}, "main.go": {{"main.init.0", 2}}}}
	made := Own{Path: "main", Links: func() (*Links, error) { return links, nil }}
	if got, err := StartupOnly([]string{"main.asm", "main.go"}, []Own{made}, newPast(), atWait); err != nil || !slices.Equal(got, []string{"main.go"}) {
		t.Errorf("called from assembly: %q (%v)", got, err)
	}
	for what, again := range map[string]*Links{
		"called":  {calls: map[string][]site{"main.go": {{"main.main", 2}}, "main.main": {{"main.again", 1}}}},
		"a value": {calls: map[string][]site{"main.go": {{"main.main", 2}}}, values: map[string]bool{"main.main": true}},
	} {
		made := Own{Path: "main", Links: func() (*Links, error) { return again, nil }}
		x := &startupOnly{pkgs: map[string]Own{"main": made}, prefixes: []string{"main"}, past: newPast(), links: map[string]*Links{}, again: map[string]bool{}}
		if got, err := x.only("main.go"); err != nil || got {
			t.Errorf("main is %s: %v (%v)", what, got, err)
		}
	}
	check("a value in another package", []Own{prog, lib, user}, newPast(), atWait, append(inMain, "lib.F", "lib.(*Early).Load")...)
}

// TestStartupOnlyOrder has the ways to write a call of f and one of wait, where
// main is. f is told if it can't come any more.
func TestStartupOnlyOrder(t *testing.T) {
	dir := t.TempDir()
	type test struct {
		name, body string
		over       bool
	}
	tests := []test{
		{"before", "f()\nwait()", true},
		{"after", "wait()\nf()", false},
		{"before on the line", "f(); wait()", true},
		{"after on the line", "wait(); f()", false},
		{"in the same loop", "for {\nf()\nwait()\n}", false},
		{"in the same loop over a range", "for range 3 {\nf()\nwait()\n}", false},
		{"in the condition of the loop", "for f() > 0 {\nwait()\n}", false},
		{"after each round", "for ; ; f() {\nwait()\n}", false},
		{"in a loop before", "for i := range 3 {\nif i > 1 {\nf()\n}\n}\nwait()", true},
		{"in a loop after", "wait()\nfor range 3 {\nf()\n}", false},
		{"a loop around both", "for {\nfor range 3 {\nf()\n}\nwait()\n}", false},
		{"goto", "again:\nf()\nif wait() > 0 {\ngoto again\n}", false},
		{"only if", "if x > 0 {\nf()\n}\nwait()", true},
		{"unlikely", "if x > 0 {\nprintln()\nwait()\n}\nf()", false},
		{"or", "if x > 0 {\nf()\n} else {\nwait()\n}", true},
		{"an error", "if err := wait(); err > 0 {\nf()\n}", false},
		{"arguments", "use(f(), wait())", true},
		{"arguments after", "use(wait(), f())", false},
		{"arguments on lines before", "use(\nf(),\nwait(),\n)", true},
		{"arguments on lines after", "use(\nwait(),\nf(),\n)", false},
		{"of the call", "wait2(\nf(),\n)", true},
		{"with the result", "f2(\nwait(),\n)", false},
		{"a struct before", "s := struct{ a int }{\na: f(),\n}\nuse(s.a, wait())", true},
		{"and", "if wait() > 0 && f() > 0 {\nx++\n}", false},
		{"and before", "if f() > 0 && wait() > 0 {\nx++\n}", true},
		{"a case", "switch wait() {\ncase 1:\nf()\n}", false},
		{"a case that is tried", "switch {\ncase f() > 0:\nx++\ncase wait() > 0:\nx++\n}", true},
		{"a case that is not tried yet", "switch {\ncase wait() > 0:\nx++\ncase f() > 0:\nx++\n}", false},
		{"select", "select {\ncase <-ch:\nf()\ndefault:\nx = wait()\n}", true},
		{"select before", "select {\ncase ch <- wait():\ncase ch <- f():\n}", false},
		{"a function around it", "func() {\nwait()\n}()\nf()", false},
		{"goto in another function", "f()\n_ = func() {\nagain:\ngoto again\n}\nwait()", true},
		{"a case on one line", "switch {\ncase wait() > 0, f() > 0:\n}", false},
	}
	// A statement can go over several lines, and then a call is on a line before
	// its arguments.
	for name, body := range map[string]string{
		"assignment": "x = %", "if": "if % > 0 {\nx++\n}", "switch": "switch % {\n}", "type switch": "switch any(%).(type) {\n}",
		"case": "switch {\ncase % > 0:\n}", "select": "select {\ncase ch <- %:\n}", "if with a call before": "if y := %; y > 0 {\nx++\n}",
	} {
		tests = append(tests,
			test{name + ", before", strings.ReplaceAll(body, "%", "wait2(\nf(),\n)"), true},
			test{name + ", after", strings.ReplaceAll(body, "%", "f2(\nwait(),\n)"), false})
	}
	for _, tc := range tests {
		name := strings.NewReplacer(" ", "_").Replace(tc.name)
		src := "package main\n\nvar x int\n\nvar ch = make(chan int)\n\nfunc f() int { return 0 }\n\nfunc f2(int) int { return f() }\n\nfunc wait() int { return 0 }\n\nfunc wait2(int) int { return 0 }\n\nfunc use(a, b int) int { return a + b }\n\nfunc main() {\n" + tc.body + "\n}\n"
		own := Own{Path: "main", Object: compile(t, dir, name, src).File, Source: func(name string) string { return filepath.Join(dir, name) }}
		own.Links = func() (*Links, error) { return ReadLinks(own.Object, "main", []string{"main"}) }
		wait := "main.wait"
		switch {
		case strings.Contains(tc.body, "wait2("):
			wait = "main.wait2"
		case strings.HasPrefix(tc.body, "func()"):
			wait = "main.main.func1"
		}
		got, err := StartupOnly([]string{"main.f"}, []Own{own}, newPast(), []proto.Frame{in(t, own, "main.main", wait, 0)})
		if err != nil || (len(got) > 0) != tc.over {
			t.Errorf("%s: %q (%v), want it: %v", tc.name, got, err, tc.over)
		}
	}
}

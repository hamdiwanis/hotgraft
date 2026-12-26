package diff

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

func TestNoArgs(t *testing.T) {
	for name, want := range map[string][3]string{
		"main.F":                                                {"main", "F", "F"},
		"example.com/a.b/c%2ed.(*T).M":                          {"example.com/a.b/c%2ed", "(*T).M", "(*T).M"},
		"x/lib.Read[go.shape.int]":                              {"x/lib", "Read[go.shape.int]", "Read[]"},
		"x/lib.(*Box[go.shape.[]y/z.T]).Get":                    {"x/lib", "(*Box[go.shape.[]y/z.T]).Get", "(*Box[]).Get"},
		"main.Box[int,main.Pair[int]].Map[a/b.C]":               {"main", "Box[int,main.Pair[int]].Map[a/b.C]", "Box[].Map[]"},
		`main.F[go.shape.struct { a/b.X int "j:\"]\"" }].func1`: {"main", `F[go.shape.struct { a/b.X int "j:\"]\"" }].func1`, "F[].func1"},
	} {
		prefix, short := cutPackage(name)
		if got := [3]string{prefix, short, noArgs(short)}; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// What the source says about calls of what functions are passed. The compiler
// says it of functions that are not generic, so these aren't: that has to be
// between what is surely so and what may be.
func TestCallsOfParameters(t *testing.T) {
	const src = `package main

type T struct{ n int }
type S struct {
	f    func() *T
	fs   []func() *T
	next *S
}
type fn func() *T
type I interface{ get() *T }

func (s *S) get() *T { return kept }
func (s S) val() *T  { return s.f() }

var kept *T
var global = func() *T { return nil }

const debug = false

func use(p *T) {}

// sure
func S1(f func() *T) *T                       { return f() }
func S2(f func() *T)                          { x := f(); use(x) }
func S3(xs []int, f func(int) *T) (out []*T)  { for _, x := range xs { out = append(out, f(x)) }; return out }
func S4(m map[int]*T, k int, f func(int) (*T, error)) (*T, error) {
	v, ok := m[k]
	if !ok {
		var err error
		if v, err = f(k); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return v, nil
}
func S5(n int, f func() *T) *T                { if f == nil { return nil }; if n > 1 && f != nil { return f() }; return nil }
func S6(f, g func() *T) (a, b *T)             { a, b = f(), g(); return }
func S7(n int, f func(*T, int) *T) (t *T)     { for i := 0; i < n; i++ { t = f(t, i) }; return t }
func S8(f func() *T, s *S)                    { s.next.next = nil; kept = f() }
func S9(f func() string) string               { return f() }

// not at all
func N1(f func() *T)                          { f() }
func N2(f func() *T)                          { defer f(); go f() }
func N3(xs []int, f func(int) bool) (n int)   { for _, x := range xs { if f(x) { n++ } }; return n }
func N4(f func(*T), t *T)                     { f(t) }
func N5(f func() (int, float64)) int          { n, _ := f(); return n }
func N6(s *S) *T                              { return s.get() }
func N7(s *S) int                             { return len(s.fs) }
func N8(f func() *T) *T                       { return global() }
func N9(f func() *T) bool                     { return f == nil }

// the compiler may say either
func M1(f func() *T)                          { _ = f() }
func M2(f func() *T)                          { if debug { kept = f() } }
func M3(f func() *T)                          { if debug { return }; f() }
func M4(f func() *T)                          { if !debug { return }; kept = f() }
func M5(f func() *T)                          { g := f; kept = g() }
func M6(s S)                                  { kept = s.f() }
func M7(s *S)                                 { kept = s.fs[0]() }
func M8(i I)                                  { kept = i.get() }
func M9(f fn)                                 { kept = f() }
func M10(fs ...func() *T)                     { kept = fs[0]() }
func M11(f any)                               { kept = f.(func() *T)() }
func M12(f func() *T)                         { kept = S1(f) }
func M13(f func() *T)                         { N1(f) }
func M14(f func() *T)                         { func() { kept = f() }() }
func M15(f func() *T)                         { panic(""); kept = f() }
func M16(f func() *T)                         { for { kept = f() } }
func M17(f func() func() *T)                  { kept = f()() }
func M18(f *func() *T)                        { kept = (*f)() }
func M19(m map[string]S)                      { x := m[""]; kept = x.next.f() }
func M20(s S)                                 { kept = s.val() }
func M21(f func() *T)                         { if f() != nil { println() } }
func M22(f func() *T, s *S)                   { if f == nil { f = s.f }; kept = f() }
func M23(f func() *T)                         { switch { case debug: kept = f() } }
func M24(f func() *T, n int)                  { goto end; kept = f(); end: }
func M25(f func() *T, n int)                  { if n > 0 { return } else { panic("") }; kept = f() }
func M26(c chan func() *T)                    { f := <-c; kept = f() }
func M27(f func() *T, seq func(func() bool))  { for range seq { kept = f() } }
func M28(f func() *T)                         { var x = [...]*T{f()}; kept = x[0] }
func M29(f func() *T, n int)                  { var a [3]int; _ = a; if len(a) == n { kept = f() } }
func M31(f func() *T)                         { for debug { kept = f() } }
func M30(f func() *T)                         { var a [3]int; _ = a; if len(a) == 2 { kept = f() } }

func main() {}
`
	o := compile(t, t.TempDir(), "a", src)
	r, err := Objects(o, o, "main")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	qualify(f)
	s, n := &sourceFile{fset, f}, 0
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || !strings.Contains("SNM", fd.Name.Name[:1]) {
			continue
		}
		n++
		g, name := s.genericFunc(fd), fd.Name.Name
		dynamic := g.uses(r, "main."+name, []*Result{r})
		for i, p := range g.Params {
			var says *Leak // of the compiler
			for _, l := range o.Leaks().Funcs[name] {
				if l.Param == i && (l.To == call || l.To == heap) && (says == nil || l.Derefs < says.Derefs) {
					says = &l
				}
			}
			may := p.Calls != "" || dynamic && p.Func >= 0
			if says != nil && says.To == call && !may || dynamic && p.Calls == "" && says != nil && says.To == call && p.Func > says.Derefs {
				t.Errorf("%s: the compiler says that %s is called: %+v, %+v", name, p.Name, says, g)
			}
			if p.Calls == always && (says == nil || says.Derefs > 0) {
				t.Errorf("%s: the compiler does not say that %s is called: %+v, %+v", name, p.Name, says, g)
			}
			switch name[0] {
			case 'S':
				if strings.HasPrefix(p.Name, "f") && p.Calls != always {
					t.Errorf("%s: %s: %+v", name, p.Name, g)
				}
			case 'N':
				if may {
					t.Errorf("%s: %s (%v): %+v", name, p.Name, dynamic, g)
				}
			}
		}
	}
	if n < 40 {
		t.Errorf("%d functions", n)
	}
}

// What is known about the instances of generic functions, of the package itself
// and of another one.
func TestInstances(t *testing.T) {
	const decls = `
var kept any

type T struct{ n int }

func (t *T) Name() string { return "" }

type Box[E any] struct {
	mu   sync.Mutex
	v    E
	make func() E
}

func (b *Box[E]) Get() E           { b.mu.Lock(); defer b.mu.Unlock(); return b.v }
func (b *Box[E]) Self() *Box[E]    { return b }
func (b *Box[E]) New() E           { return b.make() }
func (b *Box[E]) Get2() E          { b.mu.Lock(); defer b.mu.Unlock(); return b.Get() }
func (b Box[E]) Val(p *E) E        { kept = p; return *p }
func Read[E any](p *E) E           { return *p }
func Same[E any](p, q *E) (*E, *E) { return q, p }
func Named[E any](p *E) (r *E)     { r = p; return }
func Shadow[E any](p *E) (r *E)    { { r := p; kept = &r }; return nil }
func Moved[E any](p E) *E          { return &p }
func Keep[E any](xs []E)           { kept = xs[0] }
func Call[E, F any](p *E, f func(*E) F) F { return f(p) }
func Two[E, F any](p *E, f func(*E) F) F  { return Call(p, f) }
func Drop[E any](p E, f func(E))   { f(p) }
func Print[E any](p *E)            { fmt.Println(len(strings.TrimSpace("a"))) }
func Sort[E any](xs []E, by func(a, b E) int) { slices.SortFunc(xs, by) }

type Pair[E any] struct{ p, q *E }

func Wrap[E any](p *E) *Pair[E]            { return &Pair[E]{p, nil} }
func Later[E any](p *E)                   { kept = func() any { return p } }
func InStruct[E any](p *E)                   { kept = struct{ p, q *E }{p, nil} }
func Label[E interface{ Name() string }](e E) func() string { return func() string { return e.Name() } }
func Copy[E any](e E, f func(string) string) string  { return os.Expand("", f) } // that lets go of what f returns
func Other[E any](e E, f fs.WalkDirFunc) error       { return fs.WalkDir(nil, "", f) }
func Plain[E any](e E, f func(string) string) string { return strings.TrimSpace(f("")) }

func Use() {
	b, x, y := &Box[int]{}, 1, &T{}
	b.Get(); b.Self(); b.New(); b.Get2(); b.Val(&x)
	Read(&x); Read(&y); Same(&x, &x); Named(&x); Shadow(&x); Moved(x)
	Keep([]int{x}); Keep([]*T{y})
	Call(&x, func(*int) *T { return y })
	Two(&x, func(*int) *T { return y })
	Drop(x, func(int) {}); Print(&x)
	Sort([]int{x}, func(a, b int) int { return a - b })
	Later(&x); InStruct(&x); Wrap(&x); Label(y); Copy(1, nil); Other(1, nil); Plain(1, nil)
	f := Read[string]
	f(nil)
}
`
	imports := "\n\nimport (\n\t\"fmt\"\n\t\"io/fs\"\n\t\"os\"\n\t\"slices\"\n\t\"strings\"\n\t\"sync\"\n)\n"
	want := map[string]string{
		"Later[go.shape.int]":                "p0 heap 0",
		"InStruct[go.shape.int]":             "p0 heap 0",
		"Wrap[go.shape.int]":                 "p0 heap 0",
		"Other[go.shape.int]":                "e0 call? 0, f1 call? 0",
		"Plain[go.shape.int]":                "f1 call? 0",
		"Copy[go.shape.int]":                 "",
		"Label[go.shape.*uint8]":             "e0 heap 0, e0 call? 0",
		"(*Box[go.shape.int]).Get":           "b0 heap 0",
		"(*Box[go.shape.int]).Get2":          "b0 heap 0, b0 call? 1",
		"(*Box[go.shape.int]).Self":          "b0 0 0",
		"(*Box[go.shape.int]).New":           "b0 call? 1",
		"Box[go.shape.int].Val":              "p1 heap 0",
		"Read[go.shape.int]":                 "",
		"Read[go.shape.string]":              "p0 0 1",
		"Read[string]":                       "p0 0 1",
		"Read[go.shape.*uint8]":              "p0 0 1",
		"Same[go.shape.int]":                 "p0 1 0, q1 0 0",
		"Named[go.shape.int]":                "p0 0 0",
		"Shadow[go.shape.int]":               "p0 heap? 0",
		"Moved[go.shape.int]":                "p0 heap 0, p0 0 0",
		"Keep[go.shape.int]":                 "",
		"Keep[go.shape.*uint8]":              "xs0 heap 1",
		"Call[go.shape.int,go.shape.*uint8]": "p0 heap 0, f1 call 0",
		"Drop[go.shape.int]":                 "",
		"Print[go.shape.int]":                "",
	}
	dir := t.TempDir()
	cfg := importcfg(t)
	lib := compileWith(t, dir, "lib", "x/lib", "package lib"+imports+decls, cfg)
	self, err := Objects(lib, lib, "x/lib")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(decls, "func Use() {")
	for _, name := range []string{"Read", "Same", "Named", "Shadow", "Moved", "Keep", "Call", "Two", "Drop", "Later", "InStruct", "Wrap", "Label", "Copy", "Other", "Plain", "Print", "Sort", "Box", "T{"} {
		body = strings.ReplaceAll(body, name, "lib."+name)
	}
	o := compileWith(t, dir, "main", "main", "package main\n\nimport \"x/lib\"\n\nfunc main() {"+strings.ReplaceAll(body, "*T", "*lib.T"), importcfgWith(t, cfg, "x/lib", lib.File))
	r, err := Objects(o, o, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		r  *Result
		rs []*Result
	}{{self, []*Result{self}}, {r, []*Result{self, r}}} {
		for name, want := range want {
			_, now, ok := tc.r.instance("x/lib."+name, tc.rs)
			var got []string
			for _, l := range now {
				got = append(got, fmt.Sprintf("%s%d %s%s %d", l.Name, l.Param, l.To, map[bool]string{true: "?"}[l.Maybe], l.Derefs))
			}
			if g := strings.Join(got, ", "); !ok || g != want {
				t.Errorf("%s in %s: %q (%v), want %q", name, tc.r.prefix, g, ok, want)
			}
		}
	}
	if _, _, ok := r.instance("x/lib.Read[go.shape.int]", []*Result{r}); ok {
		t.Error("known without the package that declares it")
	}
}

func TestGenericLeaks(t *testing.T) {
	g := Generic{File: "/a.go", Params: []Param{{Name: "p", Func: 1}, {Name: "f", Calls: always}, {Name: "g", Calls: maybe}}, Results: []string{"r", "~r1"}}
	calls := []Leak{{Param: 1, Name: "f", To: call}, {Param: 2, Name: "g", To: call, Maybe: true}}
	unknown := []Leak{{}}
	p := func(to string, derefs int, maybe bool) []Leak {
		return append([]Leak{{0, "p", to, derefs, maybe}}, calls...)
	}
	for _, tc := range []struct {
		flows []Flow
		want  []Leak
	}{
		{nil, calls},
		{[]Flow{{"/a.go:1:2", "p", "{heap}", 1}}, p(heap, 1, false)},
		{[]Flow{{"/a.go:1:2", "p", "{storage for x}", 1}}, p(heap, 1, false)},
		{[]Flow{{"/a.go:1:2", "p", "q", 1}}, p(heap, 1, false)},
		{[]Flow{{"/a.go:1:2", "p", "r", 0}}, p("0", 0, false)},
		{[]Flow{{"/a.go:1:2", "p", "~r1", 2}}, p("1", 2, false)},
		{[]Flow{{"/a.go:1:2", "p", "r", 0}, {"/a.go:3:2", "r", "", 0}}, p(heap, 0, true)}, // r, or a variable of that name
		{[]Flow{{"/a.go:3:2", "p", "", 0}}, p(heap, 0, true)},                             // the same
		{[]Flow{{"/a.go:3:2", "p", "", 0}, {"/a.go:1:2", "p", "r", 1}}, append(p(heap, 0, true)[:1:1], p("0", 1, false)...)},
		{[]Flow{{"/a.go:1:2", "p", "", 0}, {"/a.go:1:2", "p", "r", 1}}, append(p(heap, 0, false)[:1:1], p("0", 1, false)...)},
		{[]Flow{{"/a.go:3:2", "x", "", 0}}, calls}, // a variable in the body
		{[]Flow{{"/a.go:3:2", "x", "r", 0}}, unknown},
		{[]Flow{{"/b.go:1:2", "p", "r", 0}}, unknown}, // another package has a function with the name
		{[]Flow{{"/b.go:3:2", "x", "", 0}}, unknown},
	} {
		if got := g.leaks(tc.flows); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %+v, want %+v", tc.flows, got, tc.want)
		}
	}
}

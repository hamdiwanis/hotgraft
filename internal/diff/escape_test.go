package diff

import (
	"fmt"
	"go/build"
	"slices"
	"strings"
	"testing"
)

// Old code that calls a function which may now keep what is on its stack: what
// the function does now, whose code it is, and if that can be called again.
func TestEscapes(t *testing.T) {
	const decls = `package main

import "strings"

var _ = strings.Contains

type T struct {
	n    int
	next *T
}

var kept *T
var hs []func()

type doer interface{ do(p *T) int }
type impl struct{ n int }

func (t *T) set(n int)              { t.n = n }
func other(p *T) int                { return p.n }
func each(f func(p *T))             { f(kept) }
func get(f func() *T)               { println(f()) }
func main()                         {}

`
	const (
		reads = "func use(p *T) int { return p.n }\n"
		keeps = "func use(p *T) int { kept = p; return p.n }\n"
		box   = "type B[E any] struct { e E; p *E; f func() *E }\n"
	)
	// Go 1.28 calls the wrapper for the method of T, and that stays.
	const embeds = "type S struct{ T }; func (t *T) use() {}; func F() { x := S{}; (*S).use(&x) }\n"
	keepsT := strings.Replace(embeds, "use() {}", "use() { kept = t }", 1)
	own, promoted := "(*S).use keeps s: F", "(*S).use ?: F"
	if slices.Contains(build.Default.ReleaseTags, "go1.28") {
		own, promoted = "", ""
	}
	for _, tc := range []struct {
		name  string
		steps []string // what the source has besides decls, one version after another
		want  string   // in the last step
	}{
		{"keeps its parameter",
			[]string{reads + `func F() { for { x := T{}; use(&x) } }`, keeps + `func F() { for { x := T{}; use(&x) } }`},
			"use keeps p: F"},
		{"keeps a copy",
			[]string{reads + `func F() { for { x := T{}; use(&x) } }`, `func use(p *T) int { q := *p; kept = &q; return p.n }
func F() { for { x := T{}; use(&x) } }`}, ""},
		{"no longer keeps it",
			[]string{keeps + `func F() { for { x := T{}; use(&x) } }`, reads + `func F() { for { x := T{}; use(&x) } }`}, ""},
		{"kept it before",
			[]string{keeps + `func F() { for { x := T{}; use(&x) } }`, `func use(p *T) int { kept = p; return p.n + 1 }
func F() { for { x := T{}; use(&x); println() } }`}, ""},
		{"what it points to",
			[]string{reads + `func F() { x := T{next: &T{}}; use(&x) }`, `func use(p *T) int { kept = p.next; return p.n }
func F() { x := T{next: &T{}}; use(&x) }`}, "use keeps p: F"},
		{"the caller has nothing on its stack",
			[]string{reads + `func F() { use(kept) }`, keeps + `func F() { use(kept) }`}, ""},
		{"edited, but does not call it",
			[]string{reads + `func F(p *T) { use(p) }; func G() { println(1) }`, keeps + `func F(p *T) { use(p) }; func G() { println(2) }`}, ""},
		{"passes a string to assembly",
			[]string{`func has(s string) bool { return s == "" }; func F() { var b [8]byte; println(has(string(b[:]))) }`,
				`func has(s string) bool { return strings.Contains(s, "x") }; func F() { var b [8]byte; println(has(string(b[:]))) }`}, ""},
		{"returns it",
			[]string{`func same(p *T) *T { return nil }; func F() { x := T{}; kept = same(&x) }`,
				`func same(p *T) *T { return p }; func F() { x := T{}; kept = same(&x) }`}, "same returns p: F"},
		{"through another function",
			[]string{reads + `func pass(q *T) { use(q) }; func F() { x := T{}; pass(&x) }`,
				keeps + `func pass(q *T) { use(q) }; func F() { x := T{}; pass(&x) }`}, "pass keeps q: F"},
		{"method",
			[]string{`func (t *T) use() {}; func F() { x := T{}; x.use() }`, `func (t *T) use() { kept = t }; func F() { x := T{}; x.use() }`},
			"(*T).use keeps t: F"},
		{"method value",
			[]string{`func (t *T) use() {}; func F() { x := T{}; f := x.use; f() }`, `func (t *T) use() { kept = t }; func F() { x := T{}; f := x.use; f() }`},
			"(*T).use keeps t: F"},
		{"method expression",
			[]string{`func (t *T) use(p *T) {}; func F(t *T) { x := T{}; f := (*T).use; f(t, &x) }`,
				`func (t *T) use(p *T) { kept = p }; func F(t *T) { x := T{}; f := (*T).use; f(t, &x) }`}, "(*T).use keeps p: F"},
		{"promoted method that becomes the type's own", []string{embeds, embeds + `func (s *S) use() { kept = &s.T }`}, own},
		{"and the reverse", []string{keepsT + `func (s *S) use() {}`, keepsT}, promoted},
		{"and the reverse, which keeps nothing", []string{embeds + `func (s *S) use() {}`, embeds}, ""},
		{"promoted method that stays", []string{embeds, embeds + `func (s *S) other() { kept = &s.T }`}, ""},
		{"interface that can only have one type",
			[]string{`func (i impl) do(p *T) int { return i.n }; func F() { var d doer = impl{1}; x := T{}; d.do(&x) }`,
				`func (i impl) do(p *T) int { kept = p; return i.n }; func F() { var d doer = impl{1}; x := T{}; d.do(&x) }`},
			"impl.do keeps p: F"},
		{"deferred",
			[]string{reads + `func F() { x := T{}; defer use(&x) }`, keeps + `func F() { x := T{}; defer use(&x) }`}, "use keeps p: F"},
		{"variadic",
			[]string{`func use(ps ...*T) {}; func F() { use(&T{}) }`, `func use(ps ...*T) { kept = ps[0] }; func F() { use(&T{}) }`},
			"use keeps ps: F"},
		{"string made for the call",
			[]string{`var s string; func use(x string) {}; func F(b []byte) { use(string(b) + "x") }`,
				`var s string; func use(x string) { s = x }; func F(b []byte) { use(string(b) + "x") }`}, "use keeps x: F"},
		{"generic",
			[]string{`func G[E any](p *E) {}; func F() { x := T{}; G(&x) }`, `var a any; func G[E any](p *E) { a = 1 }; func F() { x := T{}; G(&x); println() }`},
			""},
		{"generic that keeps its parameter",
			[]string{box + `func G[E any](p *E, b *B[E]) {}; func F() { x := 1; G(&x, &B[int]{}) }`, box + `func G[E any](p *E, b *B[E]) { b.p = p }; func F() { x := 1; G(&x, &B[int]{}) }`},
			"G[go.shape.int] keeps p: F"},
		{"generic that keeps it in a closure",
			[]string{box + `func G[E any](p *E, b *B[E]) { b.f = func() *E { return b.p } }; func F() { x := 1; G(&x, &B[int]{}) }`,
				box + `func G[E any](p *E, b *B[E]) { b.f = func() *E { return p } }; func F() { x := 1; G(&x, &B[int]{}) }`},
			"G[go.shape.int] keeps p: F"},
		{"generic that returns it",
			[]string{`func G[E any](p, q *E) *E { return p }; func F() { x, y := T{}, T{}; kept = G(&x, &y) }`,
				`func G[E any](p, q *E) *E { return q }; func F() { x, y := T{}, T{}; kept = G(&x, &y) }`},
			"G[go.shape.struct { main.n int; main.next *main.T }] returns q: F"},
		{"generic that kept it before",
			[]string{`var a any; func G[E any](p *E) { a = p }; func F() { x := 1; G(&x) }`, `var a any; func G[E any](p *E) { a = p; println() }; func F() { x := 1; G(&x); println() }`}, ""},
		{"generic with an instance that keeps something",
			[]string{box + `func G[E any](p *E, b *B[E]) {}; func F() { x, y := 1, &T{}; G(&x, &B[int]{}); G(&y, &B[*T]{}) }`,
				box + `func G[E any](p *E, b *B[E]) { b.e = *p }; func F() { x, y := 1, &T{}; G(&x, &B[int]{}); G(&y, &B[*T]{}) }`},
			"G[go.shape.*uint8] keeps p: F"},
		{"generic with its parameters swapped",
			[]string{`var a any; func G[E any](p, q *E) { a = p }; func F() { x, y := 1, 2; G(&x, &y) }`, `var a any; func G[E any](q, p *E) { a = p }; func F() { x, y := 1, 2; G(&x, &y) }`},
			"G[go.shape.int] keeps p: F"},
		{"generic called through another",
			[]string{box + `func G[E any](p *E, b *B[E]) {}; func H[E any](q *E, b *B[E]) { G(q, b) }; func F() { x := 1; H(&x, &B[int]{}) }`,
				box + `func G[E any](p *E, b *B[E]) { b.p = p }; func H[E any](q *E, b *B[E]) { G(q, b) }; func F() { x := 1; H(&x, &B[int]{}) }`},
			"H[go.shape.int] keeps q: F"},
		{"generic that calls one that isn't",
			[]string{reads + `func G[E any](p *T, e E) { use(p) }; func F() { x := T{}; G(&x, 1) }`, keeps + `func G[E any](p *T, e E) { use(p) }; func F() { x := T{}; G(&x, 1) }`},
			"G[go.shape.int] keeps p: F"},
		{"method of a generic type",
			[]string{box + `func (b *B[E]) use() {}; func F() { b := B[int]{}; b.use() }`, box + `func (b *B[E]) use() { println(b.e) }; func F() { b := B[int]{}; b.use() }`}, ""},
		{"method of a generic type that keeps it",
			[]string{box + `func (b *B[E]) use() {}; func F() { b := B[int]{}; b.use() }`, box + `func (b *B[E]) use() { b.p = &b.e }; func F() { b := B[int]{}; b.use() }`},
			"(*B[go.shape.int]).use keeps b: F"},
		{"method value of a generic type",
			[]string{box + `func (b *B[E]) use() {}; func F() { b := B[int]{}; f := b.use; f() }`, box + `func (b *B[E]) use() { println(b.e) }; func F() { b := B[int]{}; f := b.use; f() }`}, ""},
		{"method value of a generic type that keeps it",
			[]string{box + `func (b *B[E]) use() {}; func F() { b := B[int]{}; f := b.use; f() }`, box + `func (b *B[E]) use() { b.p = &b.e }; func F() { b := B[int]{}; f := b.use; f() }`},
			"(*B[int]).use keeps b: F"},
		{"generic function in a variable",
			[]string{box + `func G[E any](p *E, b *B[E]) {}; func F() { x := 1; f := G[int]; f(&x, &B[int]{}) }`,
				box + `func G[E any](p *E, b *B[E]) { b.p = p }; func F() { x := 1; f := G[int]; f(&x, &B[int]{}) }`},
			"G[int] keeps p: F"},
		{"generic that begins to use a result",
			[]string{box + `func G[E any](f func() *E, b *B[E]) { f() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}) }`,
				box + `func G[E any](f func() *E, b *B[E]) { b.p = f() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}) }`},
			"G[go.shape.int] calls f: F"},
		{"generic that may begin to use a result",
			[]string{box + `func G[E any](f func() *E, b *B[E]) { f() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}) }`,
				box + `func G[E any](f func() *E, b *B[E]) { g := f; b.p = g() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}) }`},
			"G[go.shape.int] ?: F"},
		{"generic that used it before",
			[]string{box + `func G[E any](f func() *E, b *B[E]) { b.p = f() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}) }`,
				box + `func G[E any](f func() *E, b *B[E]) { println(); b.p = f() }; func F() { x := 1; G(func() *int { return &x }, &B[int]{}); println() }`}, ""},
		{"generic that calls what is in its parameter",
			[]string{box + `func (b *B[E]) use() {}; func F() { x := 1; b := B[int]{f: func() *int { return &x }}; b.use() }`,
				box + `func (b *B[E]) use() { b.p = b.f() }; func F() { x := 1; b := B[int]{f: func() *int { return &x }}; b.use() }`},
			"(*B[go.shape.int]).use ?: F"},
		{"generic that passes a function on",
			[]string{`func call(f func() *T) { f() }; func G[E any](f func() *T, e E) { call(f) }; func F() { x := T{}; G(func() *T { return &x }, 1) }`,
				`func call(f func() *T) { kept = f() }; func G[E any](f func() *T, e E) { call(f) }; func F() { x := T{}; G(func() *T { return &x }, 1) }`},
			"G[go.shape.int] ?: F"},
		{"generic function that is gone and back, and keeps it then",
			[]string{box + `func G[E any](p *E, b *B[E]) {}; func F() { x := 1; G(&x, &B[int]{}) }`, box + `func F() {}`,
				box + `func G[E any](p *E, b *B[E]) { b.p = p }; func F() { x := 1; G(&x, &B[int]{}); println() }`},
			"G[go.shape.int] keeps p: F, G[go.shape.int] keeps p: G[int] again"},
		{"function that a closure returns to",
			[]string{`func call(f func() *T) { f() }; func F() { x := T{}; call(func() *T { return &x }) }`,
				`func call(f func() *T) { kept = f() }; func F() { x := T{}; call(func() *T { return &x }) }`}, "call calls f: F"},
		{"closure keeps what it captures",
			[]string{`func F() { x := T{}; p := &x; each(func(*T) { println(p.n) }) }`, `func F() { x := T{}; p := &x; each(func(*T) { kept = p }) }`},
			"F.func1 ?: F"},
		{"closure passes on what it captures",
			[]string{reads + `func F() { x := T{}; p := &x; each(func(*T) { use(p) }) }`, keeps + `func F() { x := T{}; p := &x; each(func(*T) { use(p) }) }`},
			"F.func1 ?: F, use keeps p: F"},
		{"closure called by name",
			[]string{`func F() { x := T{}; f := func(p *T) {}; f(&x) }`, `func F() { x := T{}; f := func(p *T) { kept = p }; f(&x) }`}, "F.func1 ?: F"},
		{"closure only passed on, both edited",
			[]string{`func F() { println(1); each(func(p *T) {}) }`, `func F() { println(2); each(func(p *T) { kept = p }) }`}, ""},
		{"closure on the heap, both edited",
			[]string{`func F(n int) { hs = append(hs, func() { println(n) }); println(1) }`,
				`func F(n int) { hs = append(hs, func() { println(n, 2) }); println(2) }`}, ""},
		{"closure that keeps its code",
			[]string{reads + `func F(n, m int) { hs = append(hs, func() { x := T{}; use(&x); println(n) }) }`,
				keeps + `func F(n, m int) { hs = append(hs, func() { x := T{}; use(&x); println(n, m) }) }`}, "use keeps p: F.func1 again"},
		{"closure that kept its code before",
			[]string{reads + `func F(n, m int) { hs = append(hs, func() { x := T{}; use(&x); println(n) }) }`,
				reads + `func F(n, m int) { hs = append(hs, func() { println(m) }) }`,
				keeps + `func F(n, m int) { hs = append(hs, func() { println(m) }) }`}, "use keeps p: F.func1 again"},
		{"closure with another number",
			[]string{`func F() { x := T{}; f := func(p *T) { println(1) }; f(&x) }`,
				`func F() { hs = append(hs, func() {}); x := T{}; f := func(p *T) { println(1) }; f(&x) }`,
				`func F() { hs = append(hs, func() {}); x := T{}; f := func(p *T) { kept = p }; f(&x) }`}, "F.func2 ?: F"},
		{"closure on the stack that keeps its code",
			[]string{reads + `func F(n, m int) { each(func(*T) { x := T{}; use(&x); println(n) }) }`,
				keeps + `func F(n, m int) { each(func(*T) { x := T{}; use(&x); println(n, m) }) }`}, "use keeps p: F"},
		{"closure on the stack that kept its code before",
			[]string{reads + `func F(n, m int) { each(func(*T) { x := T{}; use(&x); println(n) }) }`,
				reads + `func F(n, m int) { each(func(*T) { println(m) }) }`,
				keeps + `func F(n, m int) { each(func(*T) { println(m) }) }`}, "use keeps p: F"},
		{"loop over a function",
			[]string{reads + `func F(seq func(func(int) bool)) { for range seq { x := T{}; defer use(&x) } }`,
				keeps + `func F(seq func(func(int) bool)) { for range seq { x := T{}; defer use(&x) } }`}, ""}, // on the heap anyway
		{"function that is gone",
			[]string{reads + `func F() { x := T{}; use(&x) }; func G() { hs = append(hs, F) }`, keeps + `func G() {}`}, "use keeps p: F again"},
		{"function that was gone and is back",
			[]string{reads + `func F() { x := T{}; use(&x) }`, reads, reads + `func F() {}`, keeps + `func F() {}`}, "use keeps p: F"},
		{"old code of an earlier version",
			[]string{reads + `func F() { x := T{}; use(&x) }`, reads + `func F() { println() }`, reads + `func F() { println(); println() }`,
				keeps + `func F() { println(); println() }`}, "use keeps p: F"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			var old Object
			var got []string
			for i, src := range tc.steps {
				now := compile(t, dir, fmt.Sprint("v", i), decls+src)
				if i > 0 {
					r, err := Objects(old, now, "main")
					if err != nil {
						t.Fatal(err)
					}
					if len(r.Warnings) > 0 {
						t.Fatalf("restarts for another reason: %q", r.Warnings)
					}
					got = describe(Escapes([]*Result{r}, old.Remains))
					if i < len(tc.steps)-1 && len(got) > 0 {
						t.Errorf("step %d: %q", i, got)
					}
					now.Remains, now.Gone = r.Remains, r.Gone
				}
				old = now
			}
			if got := strings.Join(got, ", "); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func describe(es []Escape) []string {
	var out []string
	for _, e := range es {
		does := "?"
		if e.Leak != nil {
			does = map[string]string{heap: "keeps ", call: "calls ", "0": "returns "}[e.Leak.To] + e.Leak.Name
		}
		s := strings.TrimPrefix(e.Func, "main.") + " " + does + ": " + strings.TrimPrefix(e.Caller, "main.")
		if e.Held {
			s += " again"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// The instances of a generic function of another package: they are what they
// were, also if a package has one for the first time.
func TestEscapesInstances(t *testing.T) {
	dir := t.TempDir()
	const use = "package %s\n\nimport \"slices\"\n\nfunc F(s []int) { %s }\n"
	var rs []*Result
	for _, p := range [][4]string{
		{"x/a", "a", "", "println(slices.Contains(s, 1))"},
		{"x/b", "b", "println(slices.Contains(s, 1))", "println(slices.Contains(s, 1), 2)"},
	} {
		r, err := Objects(compilePkg(t, dir, p[1]+"1", p[0], strings.Replace(fmt.Sprintf(use, p[1], p[2]), "import", map[bool]string{true: "import _", false: "import"}[p[2] == ""], 1)),
			compilePkg(t, dir, p[1]+"2", p[0], fmt.Sprintf(use, p[1], p[3])), p[0])
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, r)
	}
	if got := describe(Escapes(rs)); len(got) > 0 {
		t.Errorf("escapes = %q", got)
	}
}

// A function whose signature changed is another one from then on. Before, its
// callers have to be left, and also itself if it calls one that keeps more.
func TestEscapesSignature(t *testing.T) {
	dir := t.TempDir()
	const (
		decls = "package main\n\ntype T struct{ n int }\n\nvar kept *T\n\nfunc main() {}\n\n"
		v1    = decls + "func use(p *T) {}\n\nfunc inner(p *T) {}\n\nfunc outer(p *T) { inner(p) }\n\nfunc F() { x := T{}; use(&x); outer(&x) }\n"
		v2    = decls + "func use(p *T, n int) { kept = p }\n\nfunc inner(p *T) {}\n\nfunc outer(p *T) { inner(p) }\n\nfunc F() { x := T{}; use(&x, 1); outer(&x) }\n"
		v3    = decls + "func use(p *T, n int) { kept = p }\n\nfunc inner(p *T) { kept = p }\n\nfunc outer(p *T, n int) { inner(p) }\n\nfunc F() { x := T{}; use(&x, 1); outer(&x, 1) }\n"
	)
	old := compile(t, dir, "v1", v1)
	for i, tc := range []struct{ src, replaced, want string }{
		{v2, "main.use", "use keeps p: F"},
		{v3, "main.outer", "inner keeps p: outer, outer keeps p: F"},
	} {
		now := compile(t, dir, fmt.Sprint("v", i+2), tc.src)
		now.Replaced = &Replaced{Funcs: map[string]string{tc.replaced: tc.replaced}}
		r, err := Objects(old, now, "main")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(describe(Escapes([]*Result{r}, old.Remains)), ", "); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.replaced, got, tc.want)
		}
		for name, c := range r.Remains {
			if name == tc.replaced || slices.Contains(c.Running, tc.replaced) || slices.Contains(c.Held, tc.replaced) {
				t.Errorf("%s: remains has it: %v", tc.replaced, r.Remains)
			}
		}
		now.Replaced, now.Remains = nil, r.Remains
		old = now
	}
}

// Old code in another package: only lib.use has new code, but callers of lib.Use
// count on it too.
func TestEscapesPackages(t *testing.T) {
	const lib = "package lib\n\nvar kept *int\n\nfunc use(p *int) { %s }\n\nfunc Use(p *int) { use(p) }\n"
	dir := t.TempDir()
	r, err := Objects(compilePkg(t, dir, "a", "x/lib", fmt.Sprintf(lib, "")), compilePkg(t, dir, "b", "x/lib", fmt.Sprintf(lib, "kept = p")), "x/lib")
	if err != nil {
		t.Fatal(err)
	}
	// main is not among what is patched: this is code it had before.
	remains := Remains{"main.F": {Running: []string{"x/lib.Use", "x/lib.Other"}}}
	if got := describe(Escapes([]*Result{{}, r}, nil, remains)); !slices.Equal(got, []string{"x/lib.Use keeps p: F"}) {
		t.Errorf("escapes = %q", got)
	}
}

// The same for a generic function: the code is in the package that uses it, and
// what its parameters are in the one that declares it.
func TestEscapesPackagesGeneric(t *testing.T) {
	const (
		lib  = "package lib\n\nvar kept *int\n\nfunc Use[E any](%s *int, e E) { %s }\n"
		main = "package main\n\nimport \"x/lib\"\n\nfunc main() {}\n\nfunc F() { x, y := 1, 2; lib.Use(&x, &y, 3) }\n"
	)
	for _, tc := range []struct{ params, body, want string }{
		{"p, q", "println(*p, 2)", ""},
		{"p, q", "kept = q", "x/lib.Use[go.shape.int] keeps q: F"},
		{"q, p", "println(*p, 1)", ""},
		{"q, p", "kept = q", "x/lib.Use[go.shape.int] keeps q: F"},
	} {
		dir, cfg := t.TempDir(), importcfg(t)
		var libs, mains []Object
		for i, src := range []string{fmt.Sprintf(lib, "p, q", "println(*p, 1)"), fmt.Sprintf(lib, tc.params, tc.body)} {
			o := compileWith(t, dir, fmt.Sprint("lib", i), "x/lib", src, cfg)
			libs = append(libs, o)
			mains = append(mains, compileWith(t, dir, fmt.Sprint("main", i), "main", main, importcfgWith(t, cfg, "x/lib", o.File)))
		}
		of := func(o []Object, pkgPath string) *Result {
			r, err := Objects(o[0], o[1], pkgPath)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		l, m := of(libs, "x/lib"), of(mains, "main")
		remains := Remains{"main.F": {Running: []string{"x/lib.Use[go.shape.int]"}}}
		if got := strings.Join(describe(Escapes([]*Result{l, m}, remains)), ", "); got != tc.want {
			t.Errorf("%s: %s: got %q, want %q", tc.params, tc.body, got, tc.want)
		}
		if tc.body != "println(*p, 1)" { // or nothing changed
			if got := describe(Escapes([]*Result{m}, remains)); !slices.Equal(got, []string{"x/lib.Use[go.shape.int] ?: F"}) {
				t.Errorf("without the package that declares it: %q", got)
			}
		}
	}
}

// Methods can have type parameters of their own since Go 1.27.
func TestEscapesGenericMethod(t *testing.T) {
	if !slices.Contains(build.Default.ReleaseTags, "go1.27") {
		t.Skip("before Go 1.27")
	}
	const src = `package main

type T struct{ p *int }

func (t *T) Do[U any](p *int, f func(U)) { %s }

type B[E any] struct{ p *E }

func (b *B[E]) Do[U any](p *E, f func(U)) { %s }

func main() {}

func F() { x := 1; (&T{}).Do(&x, func(int) {}); (&B[int]{}).Do(&x, func(string) {}) }
`
	dir := t.TempDir()
	old := compile(t, dir, "v0", fmt.Sprintf(src, "", ""))
	for i, tc := range []struct{ ofT, ofB, want string }{
		{"println(*p)", "println(p)", ""},
		{"t.p = p", "", "(*T).Do[go.shape.int] keeps p: F"},
		{"", "b.p = p", "(*B[go.shape.int]).Do[go.shape.string] keeps p: F"},
	} {
		r, err := Objects(old, compile(t, dir, fmt.Sprint("v", i+1), fmt.Sprintf(src, tc.ofT, tc.ofB)), "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Changed) == 0 || len(r.Warnings) > 0 {
			t.Errorf("%q %q: changed %q, warnings %q", tc.ofT, tc.ofB, r.Changed, r.Warnings)
		}
		if got := strings.Join(describe(Escapes([]*Result{r})), ", "); got != tc.want {
			t.Errorf("%q %q: got %q, want %q", tc.ofT, tc.ofB, got, tc.want)
		}
	}
}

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
			"G[go.shape.struct { main.n int; main.next *main.T }] ?: F"},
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

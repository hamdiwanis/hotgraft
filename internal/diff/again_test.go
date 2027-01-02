package diff

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestCheckAgain changes the initial value of a, and sometimes of others.
func TestCheckAgain(t *testing.T) {
	const decls = `package main

import (
	"fmt"
	"sync"
	"time"
)

var (
	_ = fmt.Sprint
	_ sync.Mutex
	_ time.Duration
)

func str(s string) string { return s + "!" }

func num(n int) int { return n + len(seen) }

var seen []int

func use(any) {}
`
	for _, tc := range []struct{ name, src, old, new, want string }{
		{"string", "var a = str(`x`)\n\nfunc main() { b := a; use(b) }", "`x`", "`y`", "main.a"},
		{"assigned", "var a = str(`x`)\n\nfunc main() { a = `z` }", "`x`", "`y`", "main.a: " + mayHave},
		{"local variable of that name", "var a = str(`x`)\n\nfunc main() { a := 1; a = 2; use(a) }", "`x`", "`y`", "main.a: " + mayHave},
		{"map", "var a = map[string]string{`x`: str(`y`)}\n\nfunc main() { for k := range a { use(k) }; use(len(a) + len(a[`x`])) }", "`y`", "`z`", "main.a"},
		{"map that is passed on", "var a = map[string]string{`x`: str(`y`)}\n\nfunc main() { use(a) }", "`y`", "`z`", "main.a: " + kept},
		{"map that is returned", "var a = map[string]string{`x`: str(`y`)}\n\nfunc get() map[string]string { return a }\n\nfunc main() { use(len(get())) }", "`y`", "`z`", "main.a: " + kept},
		{"element of a map assigned", "var a = map[string]string{`x`: str(`y`)}\n\nfunc main() { a[`x`] = `z` }", "`y`", "`z`", "main.a: " + mayHave},
		{"map that is cleared", "var a = map[string]string{`x`: str(`y`)}\n\nfunc main() { clear(a) }", "`y`", "`z`", "main.a: " + mayHave},
		{"slice in a map that is passed on", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { use(a[`x`]) }", "`y`", "`z`", "main.a: " + partly},
		{"field assigned through a pointer", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) set() { t.n = 2 }\n\nfunc main() { a.set() }", "mk(1)", "mk(3)", "main.a: " + mayHave + " (field n)"},
		{"all of it assigned through a pointer", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) set() { *t = T{} }\n\nfunc main() { a.set() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"method that only reads", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) get() int { return t.n }\n\nfunc main() { use(a.get()) }", "mk(1)", "mk(3)", "main.a"},
		{"method that keeps it", "type T struct{ n int }\n\nvar a = mk(1)\n\nvar last *T\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) get() int { last = t; return t.n }\n\nfunc main() { use(a.get()) }", "mk(1)", "mk(3)", "main.a: " + kept},
		{"method as a value", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) get() int { return t.n }\n\nfunc main() { f := a.get; use(f()) }", "mk(1)", "mk(3)", "main.a: " + kept},
		{"element kept in a loop", "type T struct{ n int }\n\nvar a = []*T{mk(1)}\n\nvar held *T\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc main() { for _, p := range a { held = p } }", "mk(1)", "mk(3)", "main.a: " + partly},
		{"element changed in a loop", "type T struct{ n int }\n\nvar a = []*T{mk(1)}\n\nvar held *T\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc main() { for _, p := range a { p.n = 3 } }", "mk(1)", "mk(3)", "main.a: " + partly},
		{"element that is another variable", "type T struct{ n int }\n\nvar a = []*T{mk(1)}\n\nvar held *T\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc main() { p := a[0]; held = p }", "mk(1)", "mk(3)", "main.a: " + partly},
		{"field of an element that is passed on", "type T struct{ n int }\n\nvar a = []*T{mk(1)}\n\nvar held *T\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc main() { for i := range a { use(a[i].n) } }", "mk(1)", "mk(3)", "main.a"},
		{"element of a type with two names", "type T struct{ n int }\n\nvar a = []*T{mk(1)}\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc set(t *T) { t.n = 5 }\n\nfunc main() { use(a[0].n); set(&T{}) }", "mk(1)", "mk(3)", "main.a: " + mayHave + " (field n)"},
		{"interface", "var a = map[string]any{`x`: str(`y`)}\n\nfunc main() { use(len(a)) }", "`y`", "`z`", "main.a: " + opaque},
		{"channel", "var a = make(chan int, num(1))\n\nfunc main() { use(len(a)) }", "num(1)", "num(2)", "main.a: computing the old one used runtime.makechan, which may have left something behind"},
		{"function", "var a = add(1)\n\nfunc add(n int) func(int) int { return func(m int) int { return n + m } }\n\nfunc main() { use(a(1)) }", "add(1)", "add(2)", "main.a"},
		{"function that counts", "var a = add(1)\n\nfunc add(n int) func() int { return func() int { n++; return n } }\n\nfunc main() { use(a()) }", "add(1)", "add(2)", "main.a: the old one has a function that may have state, main.add.func1"},
		{"function with a pointer", "var a = add(1)\n\nfunc add(n int) func() int { p := new(int); return func() int { *p++; return *p + n } }\n\nfunc main() { use(a()) }", "add(1)", "add(2)", "main.a: the old one has a function that may have state, main.add.func1"},
		{"table of functions that count", "var a = []func() int{add(1)}\n\nfunc add(n int) func() int { return func() int { n++; return n } }\n\nfunc main() { use(a[0]()) }", "add(1)", "add(2)", "main.a: the old one has a function that may have state, main.add.func1"},
		{"text in a map that is appended", "var a = map[string]string{`x`: str(`y`)}\n\nvar all []string\n\nfunc main() { all = append(all, a[`x`]) }", "`y`", "`z`", "main.a"},
		{"slice in a map that is appended", "var a = map[string][]string{`x`: {str(`y`)}}\n\nvar all [][]string\n\nfunc main() { all = append(all, a[`x`]) }", "`y`", "`z`", "main.a: " + partly},
		{"slice that is appended to", "var a = []string{str(`y`)}\n\nfunc main() { use(len(append(a, `x`))) }", "`y`", "`z`", "main.a: " + mayHave},
		{"assigned by generic code to others", "type t struct{ m map[string]string }\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\ntype other struct{ n int }\n\nvar o other\n\nfunc set[P any](p *P, v P) { *p = v }\n\nfunc main() { set(&o, other{}); use(len(a.m)) }", "`y`", "`z`", "main.a"},
		{"assigned by generic code", "type t struct{ m map[string]string }\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\nfunc set[P any](p *P, v P) { *p = v }\n\nfunc (x *t) reset() { set(x, t{}) }\n\nfunc main() { a.reset(); use(len(a.m)) }", "`y`", "`z`", "main.a: " + mayHave},
		{"assigned by a generic method", "type t struct{ m map[string]string }\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\ntype setter[P any] struct{}\n\nfunc (setter[P]) set(p *P, v P) { *p = v }\n\nfunc (x *t) reset() { setter[t]{}.set(x, t{}) }\n\nfunc main() { a.reset(); use(len(a.m)) }", "`y`", "`z`", "main.a: " + mayHave},
		{"assigned under another name of the type", "type t struct{ m map[string]string }\n\ntype u = t\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\nvar none t\n\nfunc reset(p *u) { *p = none }\n\nfunc main() { reset(&none); use(len(a.m)) }", "`y`", "`z`", "main.a: " + mayHave},
		{"assigned to what a function returns", "type t struct{ m map[string]string }\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\nfunc (x *t) self() *t { return x }\n\nfunc main() { *a.self() = t{}; use(len(a.m)) }", "`y`", "`z`", "main.a: " + kept},
		{"assigned to what a function returns, of another type", "type t struct{ m map[string]string }\n\nfunc mk(s string) *t { return &t{map[string]string{s: s}} }\n\nvar a = mk(`y`)\n\nvar n int\n\nfunc count() *int { return &n }\n\nfunc main() { *count() = len(a.m) }", "`y`", "`z`", "main.a"},
		{"old one appended", "var a = reg(1)\n\nvar all []int\n\nfunc reg(n int) int { all = append(all, n); return n }\n\nfunc main() { use(a) }", "reg(1)", "reg(2)", "main.a: computing the old one used main.all, which the program may change"},
		{"old one printed", "var a = say(1)\n\nfunc say(n int) int { fmt.Println(n); return n }\n\nfunc main() { use(a) }", "say(1)", "say(2)", "main.a: computing the old one used fmt.Println, which may have left something behind"},
		{"old one printed through a function value", "var a = call(say)\n\nfunc call(f func() int) int { return f() }\n\nfunc say() int { fmt.Println(1); return 1 }\n\nfunc main() { use(a) }", "call(say)", "call(say) + 1", "main.a: computing the old one used fmt.Println, which may have left something behind"},
		{"a function that prints is only stored", "var a = []func() int{say}\n\nvar n = 1\n\nfunc say() int { fmt.Println(1); return 1 }\n\nfunc more() []func() int { return nil }\n\nfunc main() { use(a[0]()); use(more()) }", "[]func() int{say}", "append(more(), say, say)", "main.a"},
		{"old one printed in a method", "type T struct{}\n\nfunc (T) String() string { fmt.Println(1); return `` }\n\nvar a = text(T{}, 1)\n\nfunc text(s fmt.Stringer, n int) string { return s.String() }\n\nfunc main() { use(a) }", "T{}, 1", "T{}, 2", "main.a: computing the old one used fmt.Println, which may have left something behind"},
		{"a method that prints is not called", "type T struct{}\n\nfunc (T) String() string { return `` }\n\nfunc (T) More() { fmt.Println(1) }\n\ntype both interface{ fmt.Stringer; More() }\n\nvar a = text(T{}, 1)\n\nfunc text(s both, n int) string { return s.String() }\n\nfunc main() { use(a) }", "T{}, 1", "T{}, 2", "main.a"},
		{"old one kept something in a method that generic code calls", "var a = put(new(sync.Map), 1)\n\nfunc put[M interface{ Store(k, v any) }](m M, n int) int { m.Store(n, n); return n }\n\nfunc main() { use(a) }", "), 1)", "), 2)", "main.a: computing the old one used sync.(*Map).Store, which may have left something behind"},
		{"old one started a goroutine", "var a = start(1)\n\nfunc start(n int) int { go use(n); return n }\n\nfunc main() { use(a) }", "start(1)", "start(2)", "main.a: computing the old one used runtime.newproc, which may have left something behind"},
		{"used by init", "var a = str(`x`)\n\nvar b string\n\nfunc init() { b = a }\n\nfunc main() { use(b) }", "`x`", "`y`", "main.init.0 may have used main.a"},
		{"computed from it", "var a = num(1)\n\nvar b = a + 1\n\nvar c = b + 1\n\nfunc main() { use(a + b + c) }", "num(1)", "num(2)", "main.a main.b main.c"},
		{"one computed from it changed", "var a = num(1)\n\nvar b = a + 1\n\nfunc main() { b++; use(a + b) }", "num(1)", "num(2)", "main.b: " + mayHave + " of main.a"},
		{"effect computed from it", "var a = num(1)\n\nvar _ = num(a)\n\nfunc main() { use(a) }", "num(1)", "num(2)", "_: what it does can't be done again of main.a"},
		{"error", "var a = fmt.Errorf(`x %d`, num(1))\n\nfunc main() { b := a; use(b) }", "num(1)", "num(2)", "main.a"},
		{"table of errors", "var a = []error{fmt.Errorf(`x %d`, num(1))}\n\nfunc main() { use(a[0]) }", "num(1)", "num(2)", "main.a: code may compare errors with those in the old one"},
		{"table of other errors", "var e = fmt.Errorf(`x`)\n\nvar a = append([]error{e}, nil)\n\nfunc main() { use(a[0]) }", "nil)", "nil, nil)", "main.a"},
		{"pointers to variables", "type K struct{ n string }\n\nvar k = K{`k`}\n\ntype R struct{ s string; k *K }\n\nvar a = []R{{str(`x`), &k}}\n\nvar held *K\n\nfunc main() { held = a[0].k }", "str(`x`)", "str(`y`)", "main.a: " + kept + " (field k)"},
		{"pointers to what it made", "type K struct{ n string }\n\ntype R struct{ s string; k *K }\n\nvar a = []R{{str(`x`), &K{`k`}}}\n\nvar held *K\n\nfunc main() { held = a[0].k }", "str(`x`)", "str(`y`)", "main.a: " + kept + " (field k)"},
		{"pointers to what a method in another variable made", "type K struct{ n string }\n\ntype R struct{ s string; k *K }\n\ntype M struct{}\n\nfunc (M) make() *K { return &K{`k`} }\n\ntype maker interface{ make() *K }\n\nvar m maker = M{}\n\nvar a = []R{{str(`x`), m.make()}}\n\nvar held *K\n\nfunc main() { held = a[0].k }", "str(`x`)", "str(`y`)", "main.a: computing the old one used main.m, which the program may change"},
		{"pointers into an array that it made", "type K struct{ n string }\n\ntype L [2]K\n\ntype R struct{ s string; k *K }\n\nvar a = []R{{str(`x`), mk()}}\n\nvar held *K\n\nfunc mk() *K { l := new(L); return &l[1] }\n\nfunc main() { held = a[0].k }", "str(`x`)", "str(`y`)", "main.a: " + kept + " (field k)"},
		{"pointers to what generic code made", "type K struct{ n string }\n\ntype R struct{ s string; k *K }\n\nvar a = []R{{str(`x`), ptr(K{`k`})}}\n\nvar held *K\n\nfunc ptr[T any](v T) *T { return &v }\n\nfunc main() { held = a[0].k }", "str(`x`)", "str(`y`)", "main.a: " + kept + " (field k)"},
		{"error of another variable", "var e = fmt.Errorf(`x`)\n\nvar a = e\n\nfunc main() { use(a) }", "a = e", "a = fmt.Errorf(`y`)", "main.a: code may compare errors with the old one"},
		{"error that becomes that of another variable", "var e = fmt.Errorf(`x`)\n\nvar a = fmt.Errorf(`y`)\n\nfunc main() { use(a) }", "fmt.Errorf(`y`)", "e", "main.a: code may compare errors with the old one"},
		{"error from a function", "var a = mk(1)\n\nfunc mk(n int) error { return fmt.Errorf(`%d`, n) }\n\nfunc main() { use(a) }", "mk(1)", "mk(2)", "main.a: code may compare errors with the old one"},
		{"goroutine", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) get() { use(t.n) }\n\nfunc main() { go a.get() }", "mk(1)", "mk(3)", "main.a: " + started},
		{"goroutine of a function", "var a = mk(1)\n\nfunc mk(n int) func() { return func() { use(n) } }\n\nfunc main() { go a() }", "mk(1)", "mk(3)", "main.a: " + started},
		{"goroutine of a field", "type T struct{ n int }\n\ntype U struct{ t *T }\n\nvar a = mk(1)\n\nfunc mk(n int) *U { return &U{&T{n}} }\n\nfunc (t *T) get() { use(t.n) }\n\nfunc main() { go a.t.get() }", "mk(1)", "mk(3)", "main.a: " + started},
		{"embedded map", "type M map[string]int\n\nfunc (m M) hit() { m[`x`]++ }\n\ntype T struct{ M; n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{M{}, n} }\n\nfunc main() { a.hit() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"embedded map in a method", "type M map[string]int\n\nfunc (m M) hit() { m[`x`]++ }\n\ntype T struct{ M; n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{M{}, n} }\n\nfunc (t *T) get() int { t.hit(); return t.n }\n\nfunc main() { use(a.get()) }", "mk(1)", "mk(3)", "main.a: " + mayHave + " (field M)"},
		{"embedded number", "type N int\n\nfunc (n *N) hit() { *n++ }\n\ntype T struct{ N; n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{0, n} }\n\nfunc main() { a.hit() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"embedded number in a method", "type N int\n\nfunc (n *N) hit() { *n++ }\n\ntype T struct{ N; n int }\n\nvar a = mk(1)\n\nfunc mk(n int) T { return T{0, n} }\n\nfunc (t *T) get() int { t.hit(); return t.n }\n\nfunc main() { use(a.get()) }", "mk(1)", "mk(3)", "main.a: code has a pointer to it"},
		{"embedded map that is not changed", "type M map[string]int\n\nfunc (m M) hit() { m[`x`]++ }\n\ntype T struct{ M; n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n: n} }\n\nfunc main() { use(a.n) }", "mk(1)", "mk(3)", "main.a"},
		{"assigned by generic code", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc zero[P any](p *P) { var z P; *p = z }\n\nfunc (t *T) set() { zero(t) }\n\nfunc main() { a.set() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"assigned by another name", "type T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) set() { var p = t; *p = *mk(0) }\n\nfunc main() { a.set() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"assigned as another type", "type T struct{ n int }\n\ntype U T\n\nvar a = mk(1)\n\nfunc mk(n int) *T { return &T{n} }\n\nfunc (t *T) set() { p := (*U)(t); *p = U{} }\n\nfunc main() { a.set() }", "mk(1)", "mk(3)", "main.a: " + mayHave},
		{"called one that counts", "var f = count()\n\nfunc count() func() int { n := 0; return func() int { n++; return n } }\n\nvar a = f()\n\nfunc main() { use(a + f()) }", "a = f()", "a = num(5)", "main.a: computing the old one used main.count.func1, which may have left something behind"},
		{"element changed by a method", "type T struct{ n int }\n\nfunc (t *T) set() { t.n = 2 }\n\nvar a = []T{{num(1)}}\n\nfunc main() { a[0].set() }", "num(1)", "num(2)", "main.a: " + mayHave + " (field n)"},
		{"copy of an element changed by a method", "type T struct{ n int }\n\nfunc (t *T) set() { t.n = 2 }\n\nvar a = []T{{num(1)}}\n\nfunc main() { for _, t := range a { t.set() } }", "num(1)", "num(2)", "main.a"},
		{"element of a list in a copy", "type T struct{ n int }\n\nfunc (t *T) set() { t.n = 2 }\n\ntype U struct{ l []T }\n\nvar a = []U{{[]T{{num(1)}}}}\n\nfunc main() { for _, u := range a { p := &u.l[0]; p.n = 2 } }", "num(1)", "num(2)", "main.a: " + mayHave + " (field l)"},
		{"field of a struct two levels down", "type T struct{ n int }\n\nfunc (t *T) set() { t.n = 2 }\n\ntype U struct{ T }\n\ntype V struct{ U; s string }\n\nvar a = mk(`x`)\n\nfunc mk(s string) *V { return &V{s: str(s)} }\n\nfunc main() { a.set() }", "mk(`x`)", "mk(`y`)", "main.a: " + mayHave + " (field n)"},
		{"through a pointer that is written out", "type T struct{ n int }\n\nfunc (t *T) set() { t.n = 2 }\n\ntype U struct{ T }\n\nvar a = mk(1)\n\nfunc mk(n int) *U { return &U{T{num(n)}} }\n\nfunc main() { (*a).set() }", "mk(1)", "mk(2)", "main.a: " + mayHave + " (field n)"},
		{"array in a list that is sliced", "var a = [][2]int{{num(1), 2}}\n\nfunc main() { copy(a[0][:], []int{5}) }", "num(1)", "num(2)", "main.a: " + mayHave},
		{"array that is read", "var a = [2]int{num(1), 2}\n\nfunc main() { for i := range a { use(a[i]) } }", "num(1)", "num(2)", "main.a"},
		{"list of numbers changed by a method", "type N int\n\nfunc (n *N) hit() { *n++ }\n\nvar a = []N{N(num(1))}\n\nfunc main() { a[0].hit() }", "num(1)", "num(2)", "main.a: " + mayHave},
		{"a map that has itself", "type M map[string]M\n\nvar a = M{str(`x`): nil}\n\nfunc main() { use(len(a)) }", "`x`", "`y`", "main.a"},
		{"set in a map", "type M map[string]bool\n\nfunc (m M) has(s string) bool { v, ok := m[s]; return v || ok }\n\nfunc (m M) add(s string) { m[s] = true }\n\nvar a = map[string]M{`x`: {str(`x`): true}}\n\nfunc main() { use(a[`x`].has(`x`)) }", "str(`x`)", "str(`y`)", "main.a"},
		{"set in a map that is added to", "type M map[string]bool\n\nfunc (m M) add(s string) { m.put(s) }\n\nfunc (m M) put(s string) { m[s] = true }\n\nvar a = map[string]M{`x`: {str(`x`): true}}\n\nfunc main() { a[`x`].add(`x`) }", "str(`x`)", "str(`y`)", "main.a: " + mayHave},
		{"set in a map that is kept", "type M map[string]bool\n\nvar last M\n\nfunc (m M) keep() { last = m }\n\nvar a = map[string]M{`x`: {str(`x`): true}}\n\nfunc main() { a[`x`].keep() }", "str(`x`)", "str(`y`)", "main.a: " + mayHave},
		{"list with a method that returns an element", "type P struct{ n int }\n\ntype L []*P\n\nfunc (l L) first() *P { return l[0] }\n\nvar a = map[string]L{`x`: {{num(1)}}}\n\nfunc main() { use(a[`x`].first().n) }", "num(1)", "num(2)", "main.a: " + mayHave},
		{"table of functions, looked up", "var a = map[string]func(string) string{str(`x`): str}\n\nfunc main() { if f, ok := a[`x`]; ok { use(f(`y`)) }; for _, f := range a { f(`z`) } }", "`x`): str", "`y`): str", "main.a"},
		{"table of functions, one kept", "var a = map[string]func(string) string{str(`x`): str}\n\nvar held func(string) string\n\nfunc main() { f := a[`x`]; if f != nil { held = f } }", "`x`): str", "`y`): str", "main.a: " + partly},
		{"table of functions, one in a closure", "var a = map[string]func(string) string{str(`x`): str}\n\nvar held func()\n\nfunc main() { f := a[`x`]; held = func() { f(`y`) } }", "`x`): str", "`y`): str", "main.a: " + partly},
		{"table of functions that captured something, one kept", "var a = map[string]func() string{`x`: mk(`x`)}\n\nvar held func() string\n\nfunc mk(s string) func() string { return func() string { return s } }\n\nfunc main() { held = a[`x`] }", "mk(`x`)", "mk(`y`)", "main.a"},
		{"method value that counts", "func (t *T) get() int { t.n++; return t.n }\n\ntype T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) func() int { return (&T{n}).get }\n\nfunc main() { use(a()) }", "mk(1)", "mk(2)", "main.a: the old one has a function that may have state, main.(*T).get-fm"},
		{"method value that only reads", "func (t *T) get() int { return t.n }\n\ntype T struct{ n int }\n\nvar a = mk(1)\n\nfunc mk(n int) func() int { return (&T{n}).get }\n\nfunc main() { use(a()) }", "mk(1)", "mk(2)", "main.a"},
		{"table of errors with state", "type E struct{ n int }\n\nfunc (e *E) Error() string { e.n++; return `` }\n\nvar a = []error{mk(1)}\n\nfunc mk(n int) error { return &E{n} }\n\nfunc main() { use(a[0]) }", "mk(1)", "mk(2)", "main.a: the old one may have an error with state, *main.E"},
		{"zone that is kept", "var a = map[string]*time.Location{str(`x`): time.UTC}\n\nvar held *time.Location\n\nfunc main() { held = a[`x`] }", "`x`): t", "`y`): t", "main.a: " + partly},
		{"slices in a map, read", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { for k, l := range a { use(k); for _, s := range l { use(s) } }; l, ok := a[`x`]; if ok && len(l) > 0 { use(l[0]) }; use(a[`x`][0]) }", "`y`", "`z`", "main.a"},
		{"slices in a map, one changed", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { for _, l := range a { l[0] = `q` } }", "`y`", "`z`", "main.a: " + partly},
		{"slices in a map, one changed by way of another variable", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { l := a[`x`]; m := l[:1]; m[0] = `q` }", "`y`", "`z`", "main.a: " + partly},
		{"slices in a map, one changed in a closure", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { l := a[`x`]; func() { l[0] = `q` }() }", "`y`", "`z`", "main.a: " + partly},
		{"slices in a map, one that goes around", "var held []string\n\nvar a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { var l, m []string; for range 2 { m = a[`x`]; l = m; m = l }; held = l }", "`y`", "`z`", "main.a: " + partly},
		{"slices in a map, one that is cut", "var a = map[string][]string{`x`: {str(`y`)}}\n\nfunc main() { for l := a[`x`]; len(l) > 0; { use(l[0]); l = l[1:] } }", "`y`", "`z`", "main.a: " + partly},
		{"rows by their address, read", "type T struct{ n int; s string }\n\nvar a = []*T{mk(1)}\n\nfunc mk(n int) *T { return &T{n, str(`x`)} }\n\nfunc main() { for _, t := range a { if t.n > 0 { use(t.s) } } }", "mk(1)", "mk(3)", "main.a"},
		{"rows by their address, changed", "type T struct{ n int; s string }\n\nvar a = []*T{mk(1)}\n\nfunc mk(n int) *T { return &T{n, str(`x`)} }\n\nfunc main() { for _, t := range a { t.n++ } }", "mk(1)", "mk(3)", "main.a: " + partly},
		{"rows by their address, overwritten", "type T struct{ n int; s string }\n\nvar a = []*T{mk(1)}\n\nfunc mk(n int) *T { return &T{n, str(`x`)} }\n\nfunc main() { for _, t := range a { *t = T{} } }", "mk(1)", "mk(3)", "main.a: " + partly},
		{"gone", "var a = str(`x`)\n\nfunc main() {}", "var a = str(`x`)", "", ""},
		{"gone with what it did", "var a = reg(1)\n\nvar all []int\n\nfunc reg(n int) int { all = append(all, n); return n }\n\nfunc main() {}", "var a = reg(1)", "", "the code of a value that is gone used main.all, which the program may change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			after := strings.Replace(tc.src, tc.old, tc.new, 1)
			if after == tc.src {
				t.Fatal("no change")
			}
			if got := checkAgain(t, decls+"\n"+tc.src+"\n", decls+"\n"+after+"\n"); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// checkAgain returns the variables that a change of package main sets again, or
// why it can't.
func checkAgain(t *testing.T, before, after string) string {
	t.Helper()
	dir, cfg := t.TempDir(), importcfg(t)
	old, now := compileWith(t, dir, "a", "main", before, cfg), compileWith(t, dir, "b", "main", after, cfg)
	d, err := Objects(old, now, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Warnings) > 0 && !d.OnlyInit {
		t.Fatalf("other changes: %v", d.Warnings)
	}
	in, err := NewInits(withInits(t, dir, "c", before, cfg), withInits(t, dir, "d", after, cfg), "main", d)
	if err != nil {
		t.Fatal(err)
	}
	uses, err := PointersIn([]string{filepath.Join(dir, "a.go"), filepath.Join(dir, "b.go")})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{old.File, now.File} {
		types, err := Instances(r, "main")
		if err != nil {
			t.Fatal(err)
		}
		uses.Merge(types)
	}
	archives := map[string]string{}
	data, err := fmtArchives()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		pkg, file, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "packagefile ")), "=")
		archives[pkg] = file
	}
	types, err := TypesIn(map[string][]byte{"/src/main.go": []byte(after)}, "main", archives)
	if err != nil {
		t.Fatal(err)
	}
	captures := Captures{}
	for pos, desc := range old.Captures() {
		_, line, _ := strings.Cut(pos, "a.go")
		// As withInits has it. Go 1.25 leaves out the folder.
		captures[filepath.ToSlash(dir)+"/main.go"+line], captures["main.go"+line] = desc, desc
	}
	made, now2 := MadeErrors(map[string][]byte{"a.go": []byte(before)}), MadeErrors(map[string][]byte{"b.go": []byte(after)})
	maps.DeleteFunc(made, func(v string, _ bool) bool { return !now2[v] })
	around := &Around{Uses: uses, Near: uses, Self: uses, Types: types, Errors: made,
		Captures: func(string) Captures { return captures }, Leaks: func(string) Leaks { return old.Leaks() }}
	err = in.Depend(around)
	if err == nil {
		err = in.CheckAgain(around)
	}
	var a *AgainError
	switch {
	case errors.As(err, &a) && a.Of != "":
		return a.Error() + " of " + a.Of
	case err != nil:
		return err.Error()
	}
	var vars []string
	for _, r := range in.Run {
		vars = append(vars, r.Vars...)
	}
	return strings.Join(slices.Compact(vars), " ")
}

// TestPointersCopies looks at what PointersIn says about copies of x.
func TestPointersCopies(t *testing.T) {
	for i, tc := range []struct{ code, want string }{
		{"_ = x", "<_ @x"},
		{"y := x; _ = y", "<_ @x @y"},
		{"f(x)", "@x"},
		{"f(len(x))", ""},
		{"f(x[1])", ""},
		{"f(l[x])", "@x"},
		{"x()", ""},
		{"x.m()", ""},
		{"f(x.m)", "@m ^m ^x.m"},
		{"f(t{x: 1})", ":x @t"},
		{"f(t{y: x})", ":y @t @x"},
		{"c <- x", "@c @x"},
		{"for range x {}", ""},
		{"x = nil", "<x @nil"},
		{"x[1].y++", "<x <y ^x.y ^y"},
		{"f(&x)", "&x"},
		{"f(&x.y)", "&x &y ^x.y ^y"},
		{"f(fmt.Sprint(x))", ""},
		{"*p = x", "*T <p @x"},
		{"q := p; *q = t{}", "*T *t <q @p @t"},
		{"var q = p; *q = x", "*T <q @p @x"},
		{"q := (*t)(p); *q = x", "*T *t <q @p @x"},
		{"q := f(); *q = x", "*()f <q @x"},
		{"*x.f() = y", "*()f @y"},
		{"q := F(); *q = x", "*? <q @x"},
		{"q := (func() *t)(nil)(); *q = x", "*? <q @nil @x"},
		{"switch q := x.(type) { case *t: *q = y }", "*t <q @x @y"},
		{"switch q := x.(type) { case *t, *T: *q = y }", "*? <q @x @y"},
		{"q, ok := x.(*t); *q = y", "*t <q @x @y"},
		{"q := f(); *q = 1", "<q"},
		{"*p++", "*T <p"},
		{"f(maps.Keys(x))", "@x"},
		{"f(maps.Clone(x))", ""},
		{"go x.m()", "%m %x"},
		{"go func() { x.m() }()", ""},
	} {
		file := filepath.Join(t.TempDir(), fmt.Sprintf("p%d.go", i))
		write(t, file, "package p\n\nimport (\"fmt\"; \"maps\")\n\nfunc (p *T) g() { "+tc.code+" }\n")
		p, err := PointersIn([]string{file})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for key := range p {
			if strings.ContainsRune("@:&<*^%", rune(key[0])) {
				got = append(got, key)
			}
		}
		slices.Sort(got)
		want := strings.Fields(tc.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", tc.code, got, want)
		}
	}
}

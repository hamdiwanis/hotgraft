package diff

import (
	"fmt"
	"maps"
	"path"
	"strings"
	"testing"
)

// Where the compiler says parameters go, as callers may count on it.
func TestLeaks(t *testing.T) {
	long := strings.Repeat("x", 250) // the compiler counts columns up to 255
	src := `package main

import (
	"strings"
	"sync/atomic"
	_ "unsafe"
)

type T struct{ next *T }
type counter struct{ n int32 }

var kept *T
var global any

func none(p *T, n int) bool             { return p.next == nil && n > 0 }
func keep(p *T)                         { kept = p }
func pass(p *T)                         { keep(p) }
func content(n int, p *T)               { kept = p.next }
func deeper(p *T)                       { kept = p.next.next }
func results(p, q *T) (*T, error, *T)   { return p, nil, q.next }
func named(p, q *T) (r *T, _ *T)        { r = p; return r, q }
func moved(p *T)                        { global = &p }
func result(p *T) (r *T)                { global = &r; return p }
func shadow(p *T) (r *T)                { { r := p; global = &r }; return nil }
func calls(f func() *T, g func() *T) *T { g(); return f() }
func many(ps ...*T)                     { kept = ps[0] }
func literal(p *T)                      { func() { kept = p }() }
func (t *T) pointer(p *T)               { kept = t }
func (t T) value(_ *T, p *T)            { kept = p }
func generic[E any](p *E)               { global = p }
func assembly(s string) bool            { return strings.Contains(s, "x") }
func pointer(c *counter)                { atomic.AddInt32(&c.n, 1) }
func ` + long + `(p *T) {}

//go:linkname elsewhere
func elsewhere(p *T)

func main() {
	x := func(p *T) {}
	var y = (func(p *T) {})
	func(p *T) {}(kept)
	x(kept)
	y(kept)
	go func(p *T) {}(kept)
	z := func() {}
	z()
	w := []func(p *T){
		func(p *T) {},
	}
	w[0](kept)
}

//line other.go:1
func line(p *T) {}
`
	want := map[string]string{
		"none": "", "keep": "p0 heap 0", "pass": "p0 heap 0", "content": "p1 heap 1", "deeper": "p0 heap 2",
		"results": "p0 0 0, q1 2 1", "named": "p0 0 0, q1 1 0", "moved": "p0 heap 0", "result": "p0 heap 0", "shadow": "p0 ? 0",
		"calls": "f0 call 0", "many": "ps0 heap 1", "literal": "p0 heap 0", "(*T).pointer": "t0 heap 0", "T.value": "p2 heap 0",
		long: "0 ? 0", "elsewhere": "0 ? 0", "line": "0 ? 0", "main": "",
		"assembly": "", "pointer": "c0 call 1", // nothing can call a string, and at most what the pointer leads to
		"a.go:39": "", "a.go:40": "", "a.go:41": "", // x, y, and the one called on the spot
	}
	got := map[string]string{}
	for name, leaks := range compile(t, t.TempDir(), "a", src).Leaks().Funcs {
		var out []string
		for _, l := range leaks {
			if l.To == "" {
				l.To = "?"
			}
			out = append(out, fmt.Sprintf("%s%d %s %d", l.Name, l.Param, l.To, l.Derefs))
		}
		got[path.Base(name)] = strings.Join(out, ", ")
	}
	for name := range maps.Keys(want) {
		if g, ok := got[name]; !ok || g != want[name] {
			t.Errorf("%s = %q (%v), want %q", name, g, ok, want[name])
		}
		delete(got, name)
	}
	if len(got) > 0 {
		t.Errorf("not wanted: %q", got)
	}
}

func TestWeaker(t *testing.T) {
	p := func(to string, derefs int) Leak { return Leak{Param: 1, Name: "p", To: to, Derefs: derefs} }
	for _, tc := range []struct {
		old, now []Leak
		want     bool
	}{
		{nil, nil, false},
		{nil, []Leak{p(heap, 0)}, true},
		{[]Leak{p(heap, 0)}, nil, false},
		{[]Leak{p(heap, 0)}, []Leak{p(heap, 1), p("0", 0), p(call, 0)}, false},
		{[]Leak{p(heap, 1)}, []Leak{p(heap, 0)}, true},
		{[]Leak{p(heap, 1)}, []Leak{p("0", 0)}, true},
		{[]Leak{p("0", 0)}, []Leak{p("0", 1)}, false},
		{[]Leak{p("0", 0)}, []Leak{p("1", 0)}, true},
		{[]Leak{p("0", 0)}, []Leak{p(heap, 0)}, true},
		{[]Leak{p(heap, 0)}, []Leak{{Param: 2, Name: "q", To: heap}}, true},
		{[]Leak{{}}, nil, false},
		{[]Leak{{}}, []Leak{{}}, true}, // both unknown
		{[]Leak{{}}, []Leak{p(heap, 0)}, true},
		{[]Leak{{Param: 1, To: call, Maybe: true}}, []Leak{p(call, 0)}, true}, // nor is it known to be there
		{[]Leak{{Param: 1, To: call, Maybe: true}}, []Leak{{Param: 1, To: call, Maybe: true}}, true},
		{[]Leak{p(call, 0)}, []Leak{{Param: 1, To: call, Maybe: true}}, false},
	} {
		if got := weaker(tc.old, tc.now) != nil; got != tc.want {
			t.Errorf("weaker(%v, %v) = %v", tc.old, tc.now, got)
		}
	}
}

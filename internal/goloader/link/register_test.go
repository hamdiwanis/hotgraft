package link

import (
	"runtime"
	"slices"
	"testing"
)

//go:noinline
func caller[T any]() string {
	pc, _, _, _ := runtime.Caller(0)
	return runtime.FuncForPC(pc).Name()
}

type pair[K, V any] struct {
	k K
	v V
}

//go:noinline
func (p *pair[K, V]) caller() string {
	return func() string {
		pc, _, _, _ := runtime.Caller(0)
		return runtime.FuncForPC(pc).Name()
	}()
}

// The runtime leaves out type arguments. If printed doesn't, a program with many
// generic functions looks like another one than its file.
func TestPrinted(t *testing.T) {
	const pkg = "github.com/hamdiwanis/hotgraft/internal/goloader/link."
	for name, want := range map[string]string{
		pkg + "caller[go.shape.[]int]":                               caller[[]int](),
		pkg + "(*pair[go.shape.[]string,go.shape.int]).caller.func1": (&pair[[]string, int]{}).caller(),
		"main.main": "main.main",
	} {
		if got := printed(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestWithoutDoubles(t *testing.T) {
	main := hostSym{"main.main", 0x100, 'T'}
	own := hostSym{"local.Get", 0x200, 'T'} // in a package called local
	get := hostSym{"Get", 0x300, 'T'}       // in C code
	data := hostSym{"local.main.x", 0x400, 'D'}
	for _, c := range []struct{ syms, want []hostSym }{
		{[]hostSym{{"local.main.main", 0x100, 'T'}, own, data, main, get}, []hostSym{own, data, main, get}},
		{[]hostSym{main, {"local.main.main", 0x100, 'T'}}, []hostSym{main}},
		{[]hostSym{own, main}, []hostSym{own, main}},
		{[]hostSym{main}, []hostSym{main}},
	} {
		if got := withoutDoubles(slices.Clone(c.syms)); !slices.Equal(got, c.want) {
			t.Errorf("%v: %v, want %v", c.syms, got, c.want)
		}
	}
}

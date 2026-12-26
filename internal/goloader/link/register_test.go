package link

import (
	"runtime"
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

package onpatch

import (
	"strings"
	"testing"
)

func TestAdd(t *testing.T) {
	var got strings.Builder
	call := func() string {
		got.Reset()
		for _, f := range All() {
			f(Patch{Funcs: []string{"x"}})
		}
		return got.String()
	}
	add := func(name string) func() {
		return Add(func(p Patch) { got.WriteString(name + p.Funcs[0] + " ") })
	}
	if s := call(); s != "" {
		t.Errorf("before: %q", s)
	}
	a, b, c := add("a"), add("b"), add("c")
	if s := call(); s != "ax bx cx " {
		t.Errorf("all: %q", s)
	}
	b()
	b() // removes nothing else
	if s := call(); s != "ax cx " {
		t.Errorf("without b: %q", s)
	}
	a()
	c()
	if s := call(); s != "" {
		t.Errorf("without any: %q", s)
	}
}

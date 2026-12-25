package trampoline

import (
	"bytes"
	"slices"
	"testing"
)

//go:noinline
func flushed(a *state, b int) int { return work() + 1 }

//go:noinline
func flushed2(a *state, b int) int { return work() + a.n + b }

// A core of an arm64 machine may run a thunk as soon as a jump leads to it. By
// then it must have been flushed from the data cache.
func TestFlushThunksFirst(t *testing.T) {
	saved := flush
	defer func() { flush = saved }()
	from := funcAddr(flushed)
	o := originalOf(from)
	if !o.hasStub {
		t.Fatal("no stub found")
	}
	var early []uintptr
	flush = func(addr uintptr, n int) {
		if bytes.Equal(code(from, len(o.code)), o.code) {
			early = append(early, addr)
		}
		saved(addr, n)
	}
	thunk, err := thunkSpace()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Redirect(flushed, flushed2); err != nil {
		t.Fatal(err)
	}
	if o.moved == 0 {
		t.Skip("no room for the jump to a thunk behind this function") // amd64
	}
	if !slices.Contains(early, thunk) {
		t.Errorf("flushed before the function changed: %#x, want the thunk at %#x", early, thunk)
	}
	if r := flushed(&state{n: 41}, 5); r != 47 {
		t.Errorf("got %d, want 47", r)
	}
}

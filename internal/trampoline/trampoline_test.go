package trampoline

import (
	"os"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

//go:noinline
func target(x int) int { return x + 1 }

//go:noinline
func replacement(x int) int { return x + 100 }

func TestRedirect(t *testing.T) {
	p, err := Redirect(target, replacement)
	_ = p
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("patched: %s", p.Info())
	os.Stderr.WriteString("calling target after patch\n")
	if got := target(1); got != 101 {
		t.Fatalf("target(1) = %d, want 101", got)
	}
	if err := p.Undo(); err != nil {
		t.Fatal(err)
	}
	if got := target(1); got != 2 {
		t.Fatalf("after undo target(1) = %d, want 2", got)
	}
}

type counter struct{ n int }

// value is a frameless leaf: on amd64 it has no stack-check prologue, so a
// goroutine can be preempted between its first instructions, inside the
// bytes a 5-byte jump replaces.
//
//go:noinline
func (c *counter) value() int { return c.n }

//go:noinline
func (c *counter) value2() int { return c.n + 1 }

// TestRedirectLeafUnderLoad flips a leaf function while goroutines spin on
// it. Before the goroutine check in quiesce.go this crashed amd64 within a
// few cycles (a goroutine resumed inside the new jump).
func TestRedirectLeafUnderLoad(t *testing.T) {
	c := &counter{n: 1}
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := 0
			for i := 0; !stop.Load(); i++ {
				for range 1000 {
					s += c.value()
				}
			}
			_ = s
		}()
	}
	defer func() { stop.Store(true); wg.Wait() }()
	for i := range 2000 {
		p, err := Redirect((*counter).value, (*counter).value2)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if err := p.Undo(); err != nil {
			t.Fatalf("cycle %d: undo: %v", i, err)
		}
	}
}

type state struct{ n int }

//go:noinline
func leaf() int { return 1 }

// work has a stack check, so a goroutine looping over ignoresArg is stopped
// in either function's stub, not always in ignoresArg's.
//
//go:noinline
func work() int { return leaf() }

// ignoresArg never reads s, so its stack-growth stub saves no register.
//
//go:noinline
func ignoresArg(s *state) int { return work() + 1 }

//go:noinline
func readsArg(s *state) int { return work() + s.n }

// TestRedirectStubDropsArg redirects a function that ignores its argument to
// one that reads it, while goroutines call it. A goroutine stopped in the old
// function's stack-growth stub resumes by jumping to its entry with only the
// old function's registers reloaded; without the check in stub.go it entered
// readsArg with the scheduler's leftover in the argument register.
func TestRedirectStubDropsArg(t *testing.T) {
	st := &state{n: 41}
	var stop atomic.Bool
	var bad atomic.Int64
	var wg sync.WaitGroup
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 2)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				for range 1000 {
					if r := ignoresArg(st); r != 2 && r != 42 {
						bad.Store(int64(r))
					}
				}
			}
		}()
	}
	defer func() { stop.Store(true); wg.Wait() }()
	for i := range 100 {
		p, err := Redirect(ignoresArg, readsArg)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if err := p.Undo(); err != nil {
			t.Fatalf("cycle %d: undo: %v", i, err)
		}
		if r := bad.Load(); r != 0 {
			t.Fatalf("cycle %d: readsArg got a bad argument (returned %d, want 42)", i, r)
		}
	}
}

// The functions below all have a stack check. The stubs of the first two
// reload no arguments, the others reload all.

//go:noinline
func oldNone(a *state, b int, f float64, s string) int { return work() + 1 }

//go:noinline
func oldBigFrame(a *state, b int, f float64, s string) int {
	var buf [6000]byte
	buf[work()] = 1
	return work() + int(buf[1])
}

//go:noinline
func oldOne(a *state, b int, f float64, s string) int { return work() + 1 + a.n - 41 }

//go:noinline
func newAll(a *state, b int, f float64, s string) int {
	return work() + a.n + b + int(f) + len(s) + 100
}

//go:noinline
func newBigFrame(a *state, b int, f float64, s string) int {
	var buf [6000]byte
	buf[work()] = 1
	return work() + a.n + b + int(f) + len(s) + 99 + int(buf[1])
}

// Redirecting a function that goroutines call without a pause must work at
// once, and never lose an argument: a goroutine is always stopped in the old
// version's stub, waiting to go on.
func TestRedirectBusy(t *testing.T) {
	type fn = func(*state, int, float64, string) int
	st := &state{n: 41}
	const old, all = 2, 1 + 41 + 7 + 2 + 3 + 100
	for _, tc := range []struct {
		name     string
		from, to fn
		reroutes bool
	}{
		{"no reloads", oldNone, newAll, true},
		{"big frame", oldBigFrame, newBigFrame, true},
		{"all reloads", oldOne, newAll, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stop atomic.Bool
			var bad, calls atomic.Int64
			var wg sync.WaitGroup
			for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
				wg.Go(func() {
					for !stop.Load() {
						for range 1000 {
							if r := tc.from(st, 7, 2, "abc"); r != old && r != all {
								bad.Store(int64(r))
							}
						}
						calls.Add(1)
					}
				})
			}
			defer func() { stop.Store(true); wg.Wait() }()
			for i := range 100 {
				p, err := Redirect(tc.from, tc.to)
				if err != nil {
					t.Fatalf("cycle %d: %v", i, err)
				}
				if r := tc.from(st, 7, 2, "abc"); r != all {
					t.Fatalf("cycle %d: got %d after the redirect, want %d", i, r, all)
				}
				for n := calls.Load(); calls.Load() == n; {
					runtime.Gosched()
				}
				if err := p.Undo(); err != nil {
					t.Fatalf("cycle %d: undo: %v", i, err)
				}
				if r := bad.Load(); r != 0 {
					t.Fatalf("cycle %d: got %d, want %d or %d", i, r, old, all)
				}
			}
			o := originals[funcAddr(tc.from)]
			if o == nil || !o.hasStub {
				t.Fatalf("no stub found: %+v", o)
			}
			if rerouted := o.moved > 0; rerouted != tc.reroutes {
				if tc.reroutes && runtime.GOARCH == "amd64" {
					t.Skip("no room for the jump after this function")
				}
				t.Errorf("rerouted: %v, want %v", rerouted, tc.reroutes)
			}
			// The changed stub must still grow the stack.
			var deep func(n int) int
			deep = func(n int) int {
				if n == 0 {
					return tc.from(st, 7, 2, "abc")
				}
				return deep(n-1) + tc.from(st, 7, 2, "abc") - old
			}
			res := make(chan int)
			for n := range 200 {
				go func() { res <- deep(n) }()
			}
			for range 200 {
				if r := <-res; r != old {
					t.Fatalf("got %d in a goroutine that grows its stack, want %d", r, old)
				}
			}
		})
	}
}

func funcAddr(f any) uintptr { return reflect.ValueOf(f).Pointer() }

//go:noinline
func twice(a *state, b int) int { return work() + 1 }

//go:noinline
func twice2(a *state, b int) int { return work() + 1 }

//go:noinline
func twice3(a *state, b int) int { return work() + a.n + b }

// The second redirect of a function has to know what it was at first: its
// entry is a jump by then.
func TestRedirectTwice(t *testing.T) {
	st := &state{n: 41}
	first := originals[funcAddr(twice)] == nil // false with -count=2
	if _, err := Redirect(twice, twice2); err != nil {
		t.Fatal(err)
	}
	o := originals[funcAddr(twice)]
	if o == nil || !o.hasStub || first && o.moved != 0 {
		t.Fatalf("after a redirect that needs no more registers: %+v", o)
	}
	if _, err := Redirect(twice, twice3); err != nil {
		t.Fatal(err)
	}
	if o.moved == 0 && runtime.GOARCH == "arm64" {
		t.Error("the stub was not rerouted")
	}
	if r := twice(st, 5); r != 47 {
		t.Errorf("got %d, want 47", r)
	}
}

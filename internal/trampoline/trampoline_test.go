package trampoline

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

// framed is a leaf with local variables: no stack check, but a frame.
//
//go:noinline
func framed(c *counter, k int) int {
	a := [3]int{1, 2, 3}
	return a[k%3] + c.n
}

//go:noinline
func framed2(c *counter, k int) int {
	a := [4]int{10, 20, 30, 40}
	return a[k%4] + c.n
}

// TestRedirectFramedUnderLoad is TestRedirectLeafUnderLoad for a function
// whose jump goes behind its frame (frame_amd64.go), with the GC walking the
// stacks of goroutines stopped before and after it.
func TestRedirectFramedUnderLoad(t *testing.T) {
	if at := originalOf(funcAddr(framed)).at; at == 0 && runtime.GOARCH == "amd64" {
		t.Error("the jump goes to the entry")
	}
	var stop atomic.Bool
	var bad atomic.Int64
	var wg sync.WaitGroup
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
		wg.Go(func() {
			for !stop.Load() {
				c := &counter{n: 100}
				for i := range 1000 {
					if r, k := framed(c, i), i%12; r != 101+k%3 && r != 110+k%4*10 {
						bad.Store(int64(r))
					}
				}
			}
		})
	}
	wg.Go(func() {
		for !stop.Load() {
			runtime.GC()
		}
	})
	defer func() { stop.Store(true); wg.Wait() }()
	for i := range 2000 {
		p, err := Redirect(framed, framed2)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if r := framed(&counter{n: 100}, 3); r != 140 {
			t.Fatalf("cycle %d: got %d after the redirect, want 140", i, r)
		}
		if err := p.Undo(); err != nil {
			t.Fatalf("cycle %d: undo: %v", i, err)
		}
		if r := bad.Load(); r != 0 {
			t.Fatalf("cycle %d: a call returned %d", i, r)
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
func oldFrame(a *state, b int, f float64, s string) int {
	var buf [300]byte
	buf[work()] = 1
	return work() + int(buf[1])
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
		{"frame", oldFrame, newAll, true},
		{"big frame", oldBigFrame, newBigFrame, true},
		{"all reloads", oldOne, newAll, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := funcAddr(tc.from)
			o := originalOf(from)
			if !o.hasStub {
				t.Fatalf("no stub found: %+v", o)
			}
			// As if another function began right behind this one.
			defer func(b []byte) { o.code = b }(o.code)
			o.code = o.code[: o.stub.hi-from : o.stub.hi-from]
			end := o.stub.hi
			behind := string(code(end, 8))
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
			if string(code(end, 8)) != behind {
				t.Error("the code behind the function changed")
			}
			if rerouted := o.moved > 0; rerouted != tc.reroutes {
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
	if o.moved == 0 {
		t.Error("the stub was not rerouted")
	}
	if r := twice(st, 5); r != 47 {
		t.Errorf("got %d, want 47", r)
	}
}

//go:noinline
func first(a *state, b int) int { return work() + 1 }

//go:noinline
func second(a *state, b int) int { return work() + 2 }

//go:noinline
func both(a *state, b int) int { return work() + a.n + b }

//go:noinline
func park(ch chan bool) { <-ch }

// waitUntilIn waits until a goroutine is in the function f of this package.
func waitUntilIn(f string) {
	for buf := make([]byte, 64<<10); !bytes.Contains(buf[:runtime.Stack(buf, true)], []byte("trampoline."+f+"(")); {
		time.Sleep(time.Millisecond)
	}
}

// All redirects of a call are made, or none: here a goroutine never gets out
// of the way of the second one.
func TestRedirectAll(t *testing.T) {
	st := &state{n: 40}
	results := func() [2]int { return [2]int{first(st, 1), second(st, 1)} }
	old, all := [2]int{2, 3}, [2]int{42, 42}
	js := []Jump{{funcAddr(first), funcAddr(both)}, {funcAddr(second), funcAddr(both)}}

	// Make the second function's stub look as if it were park, where a
	// goroutine waits.
	mu.Lock()
	o := originalOf(js[1].From)
	saved, had, moved := o.stub, o.hasStub, o.moved
	o.stub, o.hasStub, o.moved = stub{lo: funcAddr(park), hi: funcAddr(park), reloads: []string{"none"}}, true, 0
	for inFunc(o.stub.lo, o.stub.hi+1) {
		o.stub.hi++
	}
	mu.Unlock()
	ch := make(chan bool)
	go park(ch)
	waitUntilIn("park")
	ps, err := RedirectAll(js)
	close(ch)
	if !errors.Is(err, errBusy) || ps != nil {
		t.Errorf("with a goroutine in the way: %v, %v", ps, err)
	}
	if r := results(); r != old {
		t.Errorf("after the failure: %v, want %v", r, old)
	}
	mu.Lock()
	o.stub, o.hasStub, o.moved = saved, had, moved
	mu.Unlock()

	for _, bad := range []Jump{{js[0].From, js[1].From}, {js[1].From + 1, js[1].To}, {0, js[1].To}} {
		if ps, err := RedirectAll([]Jump{js[0], bad}); err == nil || ps != nil {
			t.Errorf("a redirect that can't be: %v, %v", ps, err)
		}
		if r := results(); r != old {
			t.Fatalf("after it: %v, want %v", r, old)
		}
	}

	if ps, err = RedirectAll(append(js, js[0])); err != nil || len(ps) != 3 {
		t.Fatal(err)
	}
	if r := results(); r != all {
		t.Errorf("redirected: %v, want %v", r, all)
	}
	for _, p := range ps {
		if err := p.Undo(); err != nil {
			t.Fatal(err)
		}
	}
	if r := results(); r != old {
		t.Errorf("undone: %v, want %v", r, old)
	}
}

// Redirects written in one stop are each checked: here goroutines call a leaf,
// which they can be stopped at the start of, and functions whose stub drops an
// argument. None may find one redirected and then another not yet.
func TestRedirectAllBusy(t *testing.T) {
	st, c := &state{n: 41}, &counter{n: 1}
	js := []Jump{
		{funcAddr((*counter).value), funcAddr((*counter).value2)},
		{funcAddr(ignoresArg), funcAddr(readsArg)},
		{funcAddr(first), funcAddr(both)},
	}
	var stop atomic.Bool
	var bad, mixed atomic.Int64
	var phase atomic.Int64 // odd from before the redirect until before the undo
	var wg sync.WaitGroup
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
		wg.Go(func() {
			for !stop.Load() {
				for range 1000 {
					in := phase.Load()
					r1 := c.value()
					if r1 != 1 && r1 != 2 {
						bad.Store(int64(r1))
					}
					r2 := ignoresArg(st)
					if r2 != 2 && r2 != 42 {
						bad.Store(int64(r2))
					}
					r3 := first(st, 9)
					if r3 != 2 && r3 != 51 {
						bad.Store(int64(r3))
					}
					if in%2 == 1 && (r1 == 2 && r2 == 2 || r2 == 42 && r3 == 2) && phase.Load() == in {
						mixed.Add(1)
					}
				}
			}
		})
	}
	defer func() { stop.Store(true); wg.Wait() }()
	for i := range 300 {
		phase.Add(1)
		ps, err := RedirectAll(js)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if a, b, d := c.value(), ignoresArg(st), first(st, 9); a != 2 || b != 42 || d != 51 {
			t.Fatalf("cycle %d: got %d, %d and %d, want 2, 42 and 51", i, a, b, d)
		}
		phase.Add(1)
		for _, p := range ps {
			if err := p.Undo(); err != nil {
				t.Fatalf("cycle %d: undo: %v", i, err)
			}
		}
		if r := bad.Load(); r != 0 {
			t.Fatalf("cycle %d: a call returned %d", i, r)
		}
	}
	if n := mixed.Load(); n > 0 {
		t.Errorf("goroutines ran old code after new %d times", n)
	}
}

// Writes that belong together wait for each other, others don't.
func TestWhenQuiet(t *testing.T) {
	c := make(chan bool)
	go park(c)
	waitUntilIn("park")
	in := funcAddr(park)
	free, busy, alone := &write{all: true}, &write{all: true, g: guard{slo: in, shi: funcEnd(in) - 1}}, &write{}
	ws := []*write{free, busy, alone}
	var rounds [2][3]bool
	var n atomic.Int32
	go func() {
		for n.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		c <- true
	}()
	err := whenQuiet(ws, func() verdict {
		for i, w := range ws {
			if w.ready() {
				rounds[n.Load()][i], w.done = true, true
			}
		}
		n.Add(1)
		return fine
	})
	if want := [2][3]bool{{false, false, true}, {true, true, false}}; err != nil || rounds != want {
		t.Errorf("written: %v, %v, want %v", rounds, err, want)
	}
}

// Copies of a function whose jump goes behind the frame share the thunk that
// takes it down.
func TestRedirectAllFramed(t *testing.T) {
	js := []Jump{{funcAddr(framed), funcAddr(noFrame)}, {funcAddr(framed3), funcAddr(noFrame)}}
	if _, err := thunkSpace(); err != nil {
		t.Fatal(err)
	}
	before := len(thunks)
	ps, err := RedirectAll(js)
	if err != nil {
		t.Fatal(err)
	}
	if used := before - len(thunks); runtime.GOARCH == "amd64" && used != 16 {
		t.Errorf("the thunks take %d bytes, want 16", used)
	}
	c := &counter{n: 5}
	if a, b := framed(c, 1), framed3(c, 1); a != -5 || b != -5 {
		t.Errorf("got %d and %d, want -5", a, b)
	}
	for _, p := range ps {
		if err := p.Undo(); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := framed(c, 1), framed3(c, 1); a != 7 || b != 13 {
		t.Errorf("undone: got %d and %d, want 7 and 13", a, b)
	}
}

// framed3 has the same frame as framed.
//
//go:noinline
func framed3(c *counter, k int) int {
	a := [3]int{7, 8, 9}
	return a[k%3] + c.n
}

//go:noinline
func noFrame(c *counter, k int) int { return -c.n }

// scanG finds the span of a PC by a binary search, for which none may overlap,
// whichever functions are redirected together.
func TestSpansDisjoint(t *testing.T) {
	var ws []*write
	kinds := map[string]int{}
	for pc := funcAddr(runtime.GC); inFunc(runtime.FuncForPC(pc).Entry(), pc); {
		entry := runtime.FuncForPC(pc).Entry()
		o := originals[entry]
		if o == nil {
			o = newOriginal(entry)
		}
		if n := len(jumpTo(0, 0)); len(o.code) >= o.at+n {
			g := o.guard(entry, n)
			if o.hasStub {
				g.slo, g.shi = o.stub.lo, o.stub.hi
			}
			ws = append(ws, &write{addr: entry, g: g})
			switch {
			case o.hasStub:
				kinds["stub"]++
			case o.at > 0:
				kinds["behind the frame"]++
			case g.hi > entry+uintptr(n):
				kinds["loop"]++
			default:
				kinds["entry"]++
			}
		}
		pc = entry + uintptr(len(o.code))
		if runtime.FuncForPC(pc) == nil {
			break
		}
	}
	t.Log(kinds)
	if len(kinds) < 4 && runtime.GOARCH == "amd64" {
		t.Error("not every kind of function is there")
	}
	ss := spansOf(ws)
	for i, s := range ss {
		if s.lo > s.hi {
			t.Fatalf("%s: the span %#x-%#x is empty", runtime.FuncForPC(s.w.addr).Name(), s.lo, s.hi)
		}
		if i > 0 && ss[i-1].hi >= s.lo {
			t.Fatalf("the spans of %s and %s overlap", runtime.FuncForPC(ss[i-1].w.addr).Name(), runtime.FuncForPC(s.w.addr).Name())
		}
	}
}

func TestSpans(t *testing.T) {
	near, stub, both, over, none := &write{g: guard{lo: 100, hi: 105}}, &write{g: guard{slo: 40, shi: 60}},
		&write{g: guard{lo: 200, hi: 214, slo: 230, shi: 235}}, &write{g: guard{lo: 300, hi: 314, slo: 310, shi: 320}}, &write{}
	got := spansOf([]*write{near, stub, both, over, none})
	want := []span{{40, 60, stub}, {102, 105, near}, {202, 214, both}, {230, 235, both}, {302, 320, over}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPages(t *testing.T) {
	at := func(addr uintptr, n int) *write { return &write{addr: addr, b: make([]byte, n)} }
	got := pagesOf([]*write{at(0x9ffe, 5), at(0x1008, 5), at(0x1ff0, 5), at(0x2000, 5), at(0x5000, 0x1000), at(0x8000, 1)}, 0x1000)
	want := []pages{{0x1000, 0x2000}, {0x5000, 0x1000}, {0x8000, 0x3000}}
	if !slices.Equal(got, want) {
		t.Errorf("got %#x, want %#x", got, want)
	}
}

type node struct {
	next *node
	n    int
}

// last is a frameless leaf whose loop starts at its second byte, right behind
// a short jump to the condition: inside the bytes a 5-byte jump replaces.
//
//go:noinline
func last(l *node) int {
	for l.next != nil {
		l = l.next
	}
	return l.n
}

//go:noinline
func last2(l *node) int { return -1 }

// A goroutine in a loop that starts in the bytes the jump replaces comes back
// to them, so the jump has to wait until it has left the function.
func TestRedirectLoopAtStart(t *testing.T) {
	end := &node{n: 7}
	for i := range 20 {
		ring := &node{}
		ring.next = ring
		res := make(chan int)
		go func() { res <- last(ring) }()
		waitUntilIn("last")
		time.AfterFunc(20*time.Millisecond, func() { ring.next = end })
		p, err := Redirect(last, last2)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if r := <-res; r != 7 {
			t.Fatalf("cycle %d: the call that was in the loop returned %d, want 7", i, r)
		}
		if r := last(end); r != -1 {
			t.Fatalf("cycle %d: got %d after the redirect, want -1", i, r)
		}
		if err := p.Undo(); err != nil {
			t.Fatalf("cycle %d: undo: %v", i, err)
		}
	}
}

package trampoline

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
)

// overwrite changes code the way a debugger does, behind the back of
// RedirectAddr, and returns what was there.
func overwrite(t *testing.T, addr uintptr, b []byte) []byte {
	t.Helper()
	old := bytes.Clone(code(addr, len(b)))
	if _, err := writeCode([]*write{{addr: addr, b: b}}); err != nil {
		t.Fatal(err)
	}
	return old
}

// trap is what debuggers write.
func trap() []byte {
	if runtime.GOARCH == "arm64" {
		return []byte{0, 0, 0x20, 0xd4} // BRK #0
	}
	return []byte{0xCC} // INT3
}

var regSymbol = sync.OnceValue(func() error { return goloader.RegSymbol(map[string]uintptr{}) })

// readProgram makes HostCode work, as the agent does.
func readProgram(t *testing.T) {
	t.Helper()
	if err := regSymbol(); err != nil {
		t.Fatal(err)
	}
	HostCode = goloader.HostCode
	t.Cleanup(func() { HostCode = func(uintptr, int) []byte { return nil } })
}

//go:noinline
func broken(x int) int { return x*3 + 1 }

//go:noinline
func broken2(x int) int { return x + 200 }

// Nothing may be written over a breakpoint: clearing it later puts the old
// byte back, into the middle of the jump.
func TestRedirectBreakpoint(t *testing.T) {
	readProgram(t)
	from := funcAddr(broken)
	at := from + uintptr(originalOf(from).at)
	n := len(jumpTo(from, funcAddr(broken2)))
	bp := trap()
	refused := func(what string, off int) {
		t.Helper()
		was := bytes.Clone(code(at, n+len(bp)))
		if _, err := Redirect(broken, broken2); !errors.Is(err, ErrBreakpoint) {
			t.Fatalf("%s at %d: got %v, want ErrBreakpoint", what, off, err)
		}
		if !Breakpoint(from) {
			t.Fatalf("%s at %d: not reported", what, off)
		}
		if now := code(at, n+len(bp)); !bytes.Equal(now, was) {
			t.Fatalf("%s at %d: the code changed from % x to % x", what, off, was, now)
		}
	}
	for off := 0; off < n; off += len(bp) {
		old := overwrite(t, at+uintptr(off), bp)
		refused("breakpoint", off)
		overwrite(t, at+uintptr(off), old)
	}
	if Breakpoint(from) {
		t.Error("a breakpoint is reported that was cleared")
	}
	overwrite(t, at+uintptr(n), overwrite(t, at+uintptr(n), bp)) // behind the jump: no matter
	p, err := Redirect(broken, broken2)
	if err != nil {
		t.Fatal(err)
	}
	if r := broken(1); r != 201 {
		t.Fatalf("got %d after the redirect, want 201", r)
	}

	// One on the jump itself: the debugger puts its first byte back.
	old := overwrite(t, at, bp)
	refused("breakpoint on the jump", 0)
	if err := p.Undo(); !errors.Is(err, ErrBreakpoint) {
		t.Fatalf("undo: got %v, want ErrBreakpoint", err)
	}
	overwrite(t, at, old)
	if err := p.Undo(); err != nil {
		t.Fatal(err)
	}
	if r := broken(1); r != 4 {
		t.Fatalf("got %d after undoing it, want 4", r)
	}

	// Something else than a breakpoint is not reported as one.
	old = overwrite(t, at, []byte{0x90, 0x90, 0x90, 0x90})
	if _, err := Redirect(broken, broken2); !errors.Is(err, errChanged) || Breakpoint(from) {
		t.Errorf("changed code: got %v, breakpoint %v", err, Breakpoint(from))
	}
	overwrite(t, at, old)
}

//go:noinline
func framedBroken(c *counter, k int) int {
	a := [3]int{1, 2, 3}
	return a[k%3] + c.n
}

// The jump keeps clear of where debuggers put the breakpoint of a function
// without a stack check: behind the first or second instruction of its frame.
// So it does no harm there, whether it is set before the patch or after it.
func TestRedirectBehindFrame(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the jump is a single instruction")
	}
	readProgram(t)
	from := funcAddr(framedBroken)
	c := &counter{n: 100}
	for _, off := range []uintptr{0, 1, 4} {
		for _, after := range []bool{false, true} {
			var old []byte
			if !after {
				old = overwrite(t, from+off, trap())
			}
			p, err := Redirect(framedBroken, framed2)
			if err != nil {
				t.Fatalf("breakpoint at %d: %v", off, err)
			}
			if after {
				old = overwrite(t, from+off, trap())
			}
			overwrite(t, from+off, old)
			if r := framedBroken(c, 3); r != 140 {
				t.Fatalf("breakpoint at %d: got %d after the redirect, want 140", off, r)
			}
			if err := p.Undo(); err != nil {
				t.Fatalf("breakpoint at %d: undo: %v", off, err)
			}
			if r := framedBroken(c, 3); r != 101 {
				t.Fatalf("breakpoint at %d: got %d after undoing it, want 101", off, r)
			}
		}
	}
}

//go:noinline
func broken3(x int) int { return x*5 + 2 }

// With a breakpoint in one, none of the functions is redirected: not those
// before it either, nor a copy that is redirected already.
func TestRedirectAllBreakpoint(t *testing.T) {
	readProgram(t)
	a, b, c, to := funcAddr(broken), funcAddr(broken3), funcAddr(ignoresArg), funcAddr(broken2)
	first, err := RedirectAddr(b, a)
	if err != nil {
		t.Fatal(err)
	}
	results := func() [2]int { return [2]int{broken(1), broken3(1)} }
	js := []Jump{{a, to}, {c, funcAddr(readsArg)}, {b, to}}
	for _, from := range []uintptr{b, a} {
		at := from + uintptr(originalOf(from).at)
		old := overwrite(t, at, trap())
		var was [][]byte
		for _, j := range js {
			was = append(was, bytes.Clone(code(j.From, 32)))
		}
		o := *originalOf(c)
		ps, err := RedirectAll(js)
		var je *JumpError
		if ps != nil || !errors.Is(err, ErrBreakpoint) || errors.Is(err, ErrNotUndone) || !errors.As(err, &je) || je.From != from {
			t.Errorf("got %v, %v, want ErrBreakpoint in %#x", ps, err, from)
		}
		for i, j := range js {
			if now := code(j.From, 32); !bytes.Equal(now, was[i]) {
				t.Errorf("the code at %#x changed from % x to % x", j.From, was[i], now)
			}
		}
		if originalOf(c).moved != o.moved {
			t.Error("a stub was changed")
		}
		overwrite(t, at, old)
	}
	if got, want := results(), [2]int{4, 4}; got != want {
		t.Errorf("after the refused patches: %v, want %v", got, want)
	}
	ps, err := RedirectAll(js)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := results(), [2]int{201, 201}; got != want {
		t.Errorf("redirected: %v, want %v", got, want)
	}
	for _, p := range append(ps, first) {
		if err := p.Undo(); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := results(), [2]int{4, 7}; got != want {
		t.Errorf("undone: %v, want %v", got, want)
	}
}

// A breakpoint that is set while a goroutine is in the way of one redirect. The
// others wait with it, so nothing was written yet.
func TestRedirectAllBreakpointLate(t *testing.T) {
	mem, err := os.OpenFile("/proc/self/mem", os.O_RDWR, 0)
	if err != nil {
		t.Skip("needs /proc/self/mem")
	}
	defer mem.Close()
	readProgram(t)
	a, b, to := funcAddr(broken), funcAddr(broken3), funcAddr(broken2)
	o := originalOf(b)
	defer func(s stub, has bool) { o.stub, o.hasStub = s, has }(o.stub, o.hasStub)
	o.stub, o.hasStub = stub{lo: funcAddr(park), hi: funcEnd(funcAddr(park)) - 1, reloads: []string{"none"}}, true
	ch := make(chan bool)
	go park(ch)
	defer close(ch)
	waitUntilIn("park")

	bp := b + uintptr(o.at)
	old := bytes.Clone(code(bp, len(trap())))
	set := make(chan error)
	var early atomic.Bool
	go func() {
		for t0 := time.Now(); time.Since(t0) < 50*time.Millisecond; runtime.Gosched() {
			if broken(1) != 4 {
				early.Store(true)
			}
		}
		_, err := mem.WriteAt(trap(), int64(bp))
		set <- err
	}()
	ps, err := RedirectAll([]Jump{{a, to}, {b, to}})
	if err := <-set; err != nil {
		t.Skip(err) // some kernels do not allow it
	}
	var je *JumpError
	if ps != nil || !errors.Is(err, ErrBreakpoint) || errors.Is(err, ErrNotUndone) || !errors.As(err, &je) || je.From != b {
		t.Errorf("got %v, %v, want ErrBreakpoint in broken3", ps, err)
	}
	if r := broken(1); r != 4 || early.Load() {
		t.Errorf("the first redirect was made: got %d, want 4", r)
	}
	if !bytes.Equal(code(bp, len(trap())), trap()) {
		t.Error("the breakpoint was overwritten")
	}
	overwrite(t, bp, old)
}

// Code is replaced only if it is what it should be, whatever word it is in, and
// what is next to it stays.
func TestSwapCode(t *testing.T) {
	buf := make([]byte, 256)
	at := (64 - int(addrOf(buf)%64)) % 64 // the start of a cache line
	area := buf[at : at+128]
	fill := func() {
		for i := range area {
			area[i] = byte(i)
		}
	}
	unit := len(trap())
	for _, n := range []int{len(jumpTo(0, 0)), 14, 20, 32} {
		next := bytes.Repeat([]byte{0xEE}, n)
		for off := 0; off+n <= len(area); off += unit {
			fill()
			was := bytes.Clone(area)
			for bad := 0; bad < n; bad++ {
				want := bytes.Clone(area[off : off+n])
				want[bad] ^= 0xFF
				if v := swapCode(addrOf(area)+uintptr(off), want, next); v == fine || v == torn {
					t.Fatalf("%d bytes at %d: %v though byte %d differs", n, off, v, bad)
				}
				if !bytes.Equal(area, was) {
					t.Fatalf("%d bytes at %d: changed though byte %d differs", n, off, bad)
				}
			}
			if v := swapCode(addrOf(area)+uintptr(off), was[off:off+n], next); v != fine {
				t.Fatalf("%d bytes at %d: %v", n, off, v)
			}
			copy(was[off:], next)
			if !bytes.Equal(area, was) {
				t.Fatalf("%d bytes at %d: % x", n, off, area)
			}
		}
	}
}

//go:noinline
func brokenStub(a *state, b int) int { return work() + 1 }

// A breakpoint in a function's prologue must not hide its stub, which decides
// how the function can be redirected (reroute.go).
func TestOriginalBreakpoint(t *testing.T) {
	readProgram(t)
	entry := funcAddr(brokenStub)
	for off := range uintptr(12) {
		if off%uintptr(len(trap())) != 0 {
			continue
		}
		delete(originals, entry)
		old := overwrite(t, entry+off, trap())
		o := originalOf(entry)
		overwrite(t, entry+off, old)
		if !o.hasStub || !bytes.Equal(o.code, code(entry, len(o.code))) {
			t.Fatalf("breakpoint at %d: stub found: %v, original % x", off, o.hasStub, o.code)
		}
	}
}

// What is known of every function in the program's file is what is in memory.
func TestHostCode(t *testing.T) {
	readProgram(t)
	for _, f := range []any{target, broken, brokenStub, oldBigFrame, bytes.Equal, runtime.GC, goloader.RegSymbol, t.Fatalf} {
		entry := funcAddr(f)
		if _, ok := originals[entry]; ok {
			continue
		}
		n := int(funcEnd(entry) - entry)
		if got := HostCode(entry, n); !bytes.Equal(got, code(entry, n)) {
			t.Errorf("%s: % x in the file, % x in memory", runtime.FuncForPC(entry).Name(), got, code(entry, n))
		}
	}
	loaded, err := goloader.Mmap(16)
	if err != nil {
		t.Fatal(err)
	}
	if got := HostCode(addrOf(loaded), 16); got != nil {
		t.Errorf("% x for code that is not in the file", got)
	}
}

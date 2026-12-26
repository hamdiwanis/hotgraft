package trampoline

import (
	"math/rand"
	"runtime"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

func TestHidingNext(t *testing.T) {
	const from = 0x401234
	for _, mask := range []uint32{0xFF, 0xFF00, 0xFF0000, 0xFFFF, 0xFFFF00, 0xFF00FF, 0xFFFFFF, 0} {
		h := hiding{mask: mask}
		fits := func(p uintptr) bool { return (uint32(p-from-5)^0xCCCCCCCC)&mask == 0 }
		r := rand.New(rand.NewSource(1))
		for range 200 {
			lo := uintptr(from + r.Intn(1<<26) - 1<<21)
			p := h.next(from, lo)
			if p < lo || p-lo > 1<<24 || !fits(p) {
				t.Fatalf("mask %#x: %#x after %#x", mask, p, lo)
			}
			if mask < 0xFF0000 { // or it takes long
				for q := lo; q < p; q++ {
					if fits(q) {
						t.Fatalf("mask %#x: %#x after %#x, but %#x fits", mask, p, lo, q)
					}
				}
			} else if p != lo && h.next(from, p-1) != p {
				t.Fatalf("mask %#x: %#x isn't the next one after %#x", mask, p, p-1)
			}
			if h.next(from, p) != p {
				t.Fatalf("mask %#x: %#x fits, but isn't taken", mask, p)
			}
		}
	}
}

// Every function of this program without a stack check: no instruction starts
// in its jump but where that has the byte of a breakpoint, and it leads where it
// should.
func TestHide(t *testing.T) {
	start, end, err := mmap.PoolRange()
	if err != nil {
		t.Fatal(err)
	}
	need, open := 0, 0
	for pc := funcAddr(runtime.GC); runtime.FuncForPC(pc) != nil; {
		f := runtime.FuncForPC(pc)
		entry := f.Entry()
		b := code(entry, int(funcEnd(entry)-entry))
		if _, ok := findStub(entry, b); !ok {
			p := placeOf(b)
			at, h := p.at, p.hide
			from := entry + uintptr(at)
			to := h.next(from, start)
			if to >= end || to-start >= 16<<20 {
				t.Errorf("%s: no address in the pool", f.Name())
			}
			jmp := h.jump(from, to)
			inst, err := x86asm.Decode(jmp, 64)
			rel, _ := inst.Args[0].(x86asm.Rel)
			if err != nil || inst.Op != x86asm.JMP || inst.Len != len(jmp) || len(jmp) != int(h.size()) || from+uintptr(len(jmp))+uintptr(rel) != to {
				t.Fatalf("%s: % x is %v (%v), not a jump from %#x to %#x", f.Name(), jmp, inst, err, from, to)
			}
			if at > 0 {
				branches(b, func(to int) {
					if to >= at && to < at+len(jmp) {
						t.Errorf("%s: a branch leads into % x at %d", f.Name(), jmp, at)
					}
				})
			}
			inside, seen := false, false
			end := len(b)
			for end > 0 && b[end-1] == int3 {
				end--
			}
			for off := at; off < min(at+len(jmp), end); {
				if off > at {
					inside = inside || off < at+5
					seen = seen || jmp[off-at] != int3
				}
				inst, err := x86asm.Decode(b[off:], 64)
				if err != nil {
					break
				}
				off += inst.Len
			}
			if inside {
				need++
			}
			if seen {
				open++
				if h != (hiding{}) {
					t.Errorf("%s: % x in % x", f.Name(), jmp, b[at:at+16])
				}
			}
		}
		for pc = entry; runtime.FuncForPC(pc) != nil && runtime.FuncForPC(pc).Entry() == entry; {
			pc += 32 // functions start at multiples of 32
		}
	}
	t.Logf("%d functions have instructions in the jump, %d can't be hidden", need, open)
	if need < 100 || open*20 > need {
		t.Errorf("%d of %d functions can't be hidden", open, need)
	}
}

type fields struct{ a, b, c int }

//go:noinline
func small1(a, b int) int { a += b; b ^= a; return a*b + 1 }

//go:noinline
func small2(p *fields) int { p.a, p.b = p.b, p.a; return p.a - 1 }

//go:noinline
func small3(n uint8) bool { return n&3 == 1 }

//go:noinline
func small4(s []int) (n int) {
	for range s {
		n++
	}
	return n
}

//go:noinline
func small5() (int, int) { return 0, 1 }

// looped has a frame, for the check of the index, and a loop right after it.
//
//go:noinline
func looped(p *[8]int, n int) int {
	for i := 0; i < n; i++ {
		p[i] = i
	}
	return n
}

var smalls = [][3]any{
	{small1, func(a, b int) int { return a*b + 100 }, func(a, b int) int { return a*b + 200 }},
	{small2, func(p *fields) int { return p.a + 100 }, func(p *fields) int { return p.a + 200 }},
	{small3, func(n uint8) bool { return n == 100 }, func(n uint8) bool { return n == 200 }},
	{small4, func(s []int) int { return len(s) + 100 }, func(s []int) int { return len(s) + 200 }},
	{small5, func() (int, int) { return 1, 100 }, func() (int, int) { return 1, 200 }},
	{looped, func(p *[8]int, n int) int { return n + 100 }, func(p *[8]int, n int) int { return n + 200 }},
}

// Breakpoints that are set in small functions after they were redirected, on
// every instruction that the jump covers: nothing changes, nor when they are
// cleared, or when the function is redirected again meanwhile.
func TestRedirectHidden(t *testing.T) {
	readProgram(t)
	calls := func() [6]int {
		x, y := small5()
		n := 0
		for i := range 256 {
			if small3(uint8(i)) {
				n += i
			}
		}
		return [6]int{small1(2, 3), small2(&fields{4, 5, 6}), n, small4(make([]int, 7)), x*1000 + y, looped(new([8]int), 6)}
	}
	before := calls()
	want := [3][6]int{{}, {106, 104, 100, 107, 1100, 106}, {206, 204, 200, 207, 1200, 206}}
	hidden := 0
	var starts []uintptr
	for _, f := range smalls {
		from := funcAddr(f[0])
		o := originalOf(from)
		if o.hasStub {
			t.Fatalf("%s has a stack check", runtime.FuncForPC(from).Name())
		}
		if o.hide.mask != 0 {
			hidden++
		}
		for off := o.at; off < o.at+int(o.hide.size()); {
			inst, err := x86asm.Decode(o.code[off:], 64)
			if err != nil {
				t.Fatal(err)
			}
			if off += inst.Len; off < o.at+int(o.hide.size()) && o.code[off] != int3 {
				starts = append(starts, from+uintptr(off))
			}
		}
	}
	if hidden < 4 || originalOf(funcAddr(looped)).at != 1 {
		t.Errorf("%d of the functions need it, and the jump in looped is at %d", hidden, originalOf(funcAddr(looped)).at)
	}
	set := func() (clear func()) {
		var olds [][]byte
		for _, a := range starts {
			olds = append(olds, overwrite(t, a, trap()))
		}
		return func() {
			for i, a := range starts {
				overwrite(t, a, olds[i])
			}
		}
	}
	redirect := func(to int) (ps []*Patch) {
		t.Helper()
		var js []Jump
		for _, f := range smalls {
			js = append(js, Jump{funcAddr(f[0]), funcAddr(f[to])})
		}
		ps, err := RedirectAll(js)
		if err != nil {
			t.Fatal(err)
		}
		if got := calls(); got != want[to] {
			t.Fatalf("after the redirect: %v, want %v", got, want[to])
		}
		return ps
	}
	used := func() (n int) {
		for _, l := range landings {
			if l != nil {
				n += len(l.used)
			}
		}
		return n
	}
	others := used()
	var ps [][]*Patch
	for i := range 20 { // more than there are addresses for some
		to := 1 + i%2
		ps = append(ps, redirect(to))
		clear := set()
		if got := calls(); got != want[to] {
			t.Fatalf("with breakpoints: %v, want %v", got, want[to])
		}
		if i%3 == 0 {
			to = 3 - to
			ps = append(ps, redirect(to))
		}
		clear()
		if got := calls(); got != want[to] {
			t.Fatalf("after clearing them: %v, want %v", got, want[to])
		}
	}
	if n := used() - others; n > 2*len(smalls) {
		t.Errorf("%d thunks for %d functions", n, len(smalls))
	}
	last := ps[len(ps)-1]
	for _, p := range last {
		if err := p.Undo(); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls(); got != want[1] && got != want[2] {
		t.Errorf("after undoing the last: %v", got)
	}
	for _, f := range smalls { // the code from before any
		from := funcAddr(f[0])
		o := originalOf(from)
		overwrite(t, from, o.code[:len(o.head)])
		copy(o.head, o.code)
		o.thunk = pages{}
	}
	if got := calls(); got != before {
		t.Errorf("in the end: %v, want %v", got, before)
	}
}

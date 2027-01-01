package heap

import (
	"strings"
	"unsafe"
)

// A goroutine's stack has more in it than the goroutine still uses. Calls that
// have returned left their pointers in the memory that later calls don't
// clear, and a server whose goroutines wait for the next request would seem to
// have everything that the last one used. So Holders looks at a stack the way the
// garbage collector does (runtime.scanstack): where a function has stopped, the
// compiler says which of its words are pointers that it will use. Variables that
// something has a pointer to are objects on the stack, and only count if there
// is one. Only a function that was preempted in the middle can have pointers
// anywhere.

// unwinder mirrors runtime.unwinder.
type unwinder struct {
	frame        stkframe
	g            uintptr
	cgoCtxt      int
	calleeFuncID uint8
	flags        uint8
}

// stkframe mirrors runtime.stkframe.
type stkframe struct {
	fn                     funcInfo
	pc, continpc           uintptr
	lr, sp, fp, varp, argp uintptr
}

// bitvector mirrors runtime.bitvector.
type bitvector struct {
	n        int32
	bytedata *uint8
}

// stackObjectRecord mirrors the one of the runtime.
type stackObjectRecord struct {
	off       int32
	size      int32
	ptrBytes  int32
	gcdataoff uint32
}

//go:linkname unwind runtime.(*unwinder).init
func unwind(u *unwinder, gp unsafe.Pointer, flags uint8)

//go:linkname unwindNext runtime.(*unwinder).next
func unwindNext(u *unwinder)

//go:linkname stackMap runtime.(*stkframe).getStackMap
func stackMap(f *stkframe, debug bool) (locals, args bitvector, objs []stackObjectRecord)

//go:linkname argBytes runtime.(*stkframe).argBytes
func argBytes(f *stkframe) uintptr

const (
	gPanic     = 32 // in a runtime.g, see schedSP
	gDefer     = 40
	gContext   = schedSP + 24
	gSyscallSP = schedSP + 48
	deferFn    = 24 // in a runtime._defer
	deferLink  = 32
)

// stack is what was found on one stack.
type stack struct {
	lo, hi uintptr
	held   bool
	u      unwinder
	n      int // objects
	objs   [1 << 10]object
	np     int // pointers to the stack itself
	ps     [1 << 12]uintptr
}

// object is a variable on the stack.
type object struct {
	lo, hi, end uintptr // the words up to end can be pointers
	seen        bool
}

// look reports whether gp has something of the values.
func (h *Holders) look(gp unsafe.Pointer) bool {
	s := &h.stack
	bounds := (*[2]uintptr)(gp)
	s.lo, s.hi, s.held, s.n, s.np = bounds[0], bounds[1], false, 0, 0
	h.live(word(uintptr(gp) + gContext))
	if p := word(uintptr(gp) + xRegs); xRegs != 0 && p != 0 {
		h.allLive(p, xRegsSize)
	}
	h.live(word(uintptr(gp) + gPanic))
	for d := word(uintptr(gp) + gDefer); d != 0; d = word(d + deferLink) {
		h.live(word(d + deferFn))
	}
	if s.held {
		return true
	}
	// Most stacks have nothing that looks like it, and then there is no need to
	// know more.
	sp, any := word(uintptr(gp)+gSyscallSP)&^7, false
	if sp == 0 {
		sp = word(uintptr(gp)+schedSP) &^ 7
	}
	if sp < s.lo || sp > s.hi {
		h.Busy = true // can't tell
		return false
	}
	for p := sp; p+8 <= s.hi && !any; p += 8 {
		w := word(p)
		any = h.maybe(w) && h.hit(w)
	}
	if !any {
		return false
	}
	last, all := "", false
	for unwind(&s.u, gp, 0); s.u.frame.pc != 0; unwindNext(&s.u) {
		f := &s.u.frame
		last = funcname(f.fn)
		async := strings.HasPrefix(last, "runtime.") && (last == "runtime.asyncPreempt" || last == "runtime.debugCallV2")
		if all || async {
			// Its registers, or what the function had when they were saved.
			if f.varp > f.sp {
				h.allLive(f.sp, f.varp-f.sp+16)
			}
			h.allLive(f.argp, argBytes(f))
			all = async
			continue
		}
		locals, args, objs := stackMap(f, false)
		h.someLive(f.varp-uintptr(locals.n)*8, locals)
		h.someLive(f.argp, args)
		if f.varp == 0 {
			continue
		}
		for i := range objs {
			o := &objs[i]
			base := f.varp
			if o.off >= 0 {
				base = f.argp
			}
			p := base + uintptr(o.off)
			if p < f.sp {
				continue // it is not there yet
			}
			if s.n == len(s.objs) {
				h.allLive(p, uintptr(o.ptrBytes))
				continue
			}
			s.objs[s.n] = object{lo: p, hi: p + uintptr(o.size), end: p + uintptr(o.ptrBytes)}
			s.n++
		}
	}
	if last != "runtime.goexit" {
		h.Busy = true // it could not be followed to where it began
		return false
	}
	// The objects have pointers to others, so this list can get longer.
	for i := 0; i < s.np && !s.held; i++ {
		for j := range s.n {
			if o := &s.objs[j]; o.lo <= s.ps[i] && s.ps[i] < o.hi && !o.seen {
				o.seen = true
				h.allLive(o.lo, o.end-o.lo)
			}
		}
	}
	if s.np == len(s.ps) {
		h.Busy = true
	}
	return s.held
}

// allLive is for words that can all be pointers.
func (h *Holders) allLive(p, n uintptr) {
	for q := p; q+8 <= p+n; q += 8 {
		h.live(word(q))
	}
}

// someLive is for the words at p that b has.
func (h *Holders) someLive(p uintptr, b bitvector) {
	for i := range uintptr(b.n) {
		if *(*uint8)(unsafe.Add(unsafe.Pointer(b.bytedata), i/8))>>(i%8)&1 != 0 {
			h.live(word(p + i*8))
		}
	}
}

// live is for a pointer that the goroutine uses.
func (h *Holders) live(p uintptr) {
	s := &h.stack
	if s.lo <= p && p < s.hi {
		if s.np < len(s.ps) {
			s.ps[s.np] = p
			s.np++
		}
		return
	}
	s.held = s.held || h.maybe(p) && h.hit(p)
}

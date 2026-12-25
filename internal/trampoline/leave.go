package trampoline

import (
	"cmp"
	"runtime"
	"slices"
	"sync"
	"time"
	"unsafe"
)

// WaitLeft waits until there is a moment at which no goroutine is in one of the
// functions at entries: running it, or going to return to it. It returns 0
// then, and otherwise, once the time is up, the entry of one that a goroutine
// is still in.
//
// If all of the functions are redirected before, nothing gets into them again
// but what they start themselves, and nothing at all after that moment. A
// goroutine that was started and has not run yet counts as being in its
// function, also in the one that the compiler makes for a go statement.
func WaitLeft(entries []uintptr, patience time.Duration) uintptr {
	if len(entries) == 0 {
		return 0
	}
	mu.Lock()
	defer mu.Unlock()
	leave.funcs = leave.funcs[:0]
	for _, e := range entries {
		leave.funcs = append(leave.funcs, extent{e, end(e)})
	}
	slices.SortFunc(leave.funcs, func(a, b extent) int { return cmp.Compare(a.lo, b.lo) })
	leave.bottom = bottom()
	t0 := time.Now()
	for wait := time.Millisecond; ; wait = min(2*wait, 50*time.Millisecond) {
		leave.in = 0
		w := stopTheWorld(0)
		forEachGRace(leaveG)
		startTheWorld(w)
		if leave.in == 0 || time.Since(t0) > patience {
			return leave.in
		}
		time.Sleep(wait)
	}
}

// extent is where the code of a function is: [lo, hi).
type extent struct{ lo, hi uintptr }

// end returns the end of the function at entry.
func end(entry uintptr) uintptr {
	n := uintptr(1)
	for inFunc(entry, entry+n) {
		n *= 2
	}
	// It is after entry+n/2, and not after entry+n.
	lo, hi := entry+n/2, entry+n
	for lo+1 < hi {
		if m := lo + (hi-lo)/2; inFunc(entry, m) {
			lo = m
		} else {
			hi = m
		}
	}
	return hi
}

// bottom is the function that all stacks of goroutines begin with,
// runtime.goexit.
var bottom = sync.OnceValue(func() extent {
	ch := make(chan uintptr)
	go func() {
		var pcs [16]uintptr
		ch <- pcs[runtime.Callers(0, pcs[:])-1]
	}()
	entry := runtime.FuncForPC(<-ch).Entry()
	return extent{entry, end(entry)}
})

// leave is used while the world is stopped, like scan (quiesce.go).
var leave struct {
	funcs  []extent // sorted
	bottom extent
	in     uintptr // the entry of one that a goroutine is in
	u      unwinder
}

// unwinder is a runtime.unwinder: what the garbage collector walks stacks with.
// Unlike gcallers it does not leave out the functions that the compiler makes
// for go and defer statements. It begins with a runtime.stkframe, and the
// layout of both is the same from Go 1.25 to 1.28; it has room to grow.
type unwinder struct {
	fn [2]uintptr
	pc uintptr // 0 after the last frame
	_  [32]uintptr
}

//go:linkname unwinderInit runtime.(*unwinder).init
func unwinderInit(u *unwinder, gp unsafe.Pointer, flags uint8)

//go:linkname unwinderNext runtime.(*unwinder).next
func unwinderNext(u *unwinder)

// unwindSilentErrors makes it stop where it can't go on, instead of ending the
// program.
const unwindSilentErrors = 2

var leaveG = func(gp unsafe.Pointer) {
	if leave.in != 0 || !hasStack(gp) {
		return
	}
	last := uintptr(0)
	for unwinderInit(&leave.u, gp, unwindSilentErrors); leave.u.pc != 0; unwinderNext(&leave.u) {
		last = leave.u.pc
		// The last function that starts at the PC or before it.
		i, j := 0, len(leave.funcs)
		for i < j {
			if m := int(uint(i+j) >> 1); leave.funcs[m].lo <= last {
				i = m + 1
			} else {
				j = m
			}
		}
		if i > 0 && last < leave.funcs[i-1].hi {
			leave.in = leave.funcs[i-1].lo
			return
		}
	}
	if last < leave.bottom.lo || last >= leave.bottom.hi {
		leave.in = leave.funcs[0].lo // there may be more, so it could be any
	}
}

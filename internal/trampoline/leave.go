package trampoline

import (
	"cmp"
	"errors"
	"fmt"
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
	setLeave(entries)
	return waitLeft(patience)
}

// setLeave says which functions leaveG looks for.
func setLeave(entries []uintptr) {
	leave.funcs = leave.funcs[:0]
	for _, e := range entries {
		leave.funcs = append(leave.funcs, extent{e, end(e)})
	}
	slices.SortFunc(leave.funcs, func(a, b extent) int { return cmp.Compare(a.lo, b.lo) })
	leave.bottom = bottom()
}

// waitLeft looks as often as it can without stopping the program for more than
// a tenth of the time: a function that is called again and again may be left
// only for moments.
func waitLeft(patience time.Duration) uintptr {
	for t0 := time.Now(); ; {
		leave.in = 0
		w := stopTheWorld(0)
		stopped := time.Now()
		forEachGRace(leaveG)
		took := time.Since(stopped)
		startTheWorld(w)
		if leave.in == 0 || time.Since(t0) >= patience {
			return leave.in
		}
		pause(min(max(10*took, 100*time.Microsecond), 50*time.Millisecond))
	}
}

// pause lets the program run for d. It doesn't sleep at the end: the runtime
// wakes goroutines whose sleep ends within a millisecond or so together. One
// that sleeps for a moment between two calls of a function would always wake
// with this one, and be in the function again when that looks. With one core
// this happens nearly every time.
func pause(d time.Duration) {
	t0 := time.Now()
	if d > 5*time.Millisecond {
		time.Sleep(d - 2*time.Millisecond)
	}
	for ok := true; ok; ok = time.Since(t0) < d {
		runtime.Gosched()
	}
}

// StillInError means that nothing was redirected, because a goroutine stayed in
// the function at Entry.
type StillInError struct{ Entry uintptr }

func (e *StillInError) Error() string {
	return fmt.Sprintf("trampoline: a goroutine is still in the function at %#x", e.Entry)
}

// RedirectAllLeft is RedirectAll at a moment at which no goroutine is in one of
// the functions at entries, as WaitLeft has it: the look at the stacks and the
// redirects are in the same stop of the world. If there is no such moment until
// the time is up, it changes nothing and returns a StillInError.
//
// Unlike with WaitLeft, goroutines can get into the functions while it waits.
func RedirectAllLeft(js []Jump, entries []uintptr, patience time.Duration, vs ...Value) ([]*Patch, error) {
	mu.Lock()
	defer mu.Unlock()
	if len(entries) == 0 {
		return redirectAll(js, vs, redirectCode)
	}
	return redirectAll(js, vs, func(ws []*write) (string, error) {
		setLeave(entries)
		setting.left = len(vs) > 0
		for _, w := range ws {
			w.left = true
		}
		for t0 := time.Now(); ; {
			// Most of the waiting is here, where it takes few stops.
			if f := waitLeft(patience - time.Since(t0)); f != 0 {
				return "", &StillInError{f}
			}
			mode, err := redirectCode(ws)
			if in := (*StillInError)(nil); !errors.As(err, &in) || time.Since(t0) >= patience {
				return mode, err
			}
		}
	})
}

// maxFrames is how many frames In looks at: those of 10,000 goroutines or so,
// which takes about 20 ms.
var maxFrames = 100_000

// In returns those of the functions at entries that a goroutine is in, after
// one look. Unlike for WaitLeft, a goroutine that is about to begin a function is
// not in it: if the function is redirected, it gets to the new code. If there is
// too much to look at, In returns none.
func In(entries []uintptr) []uintptr {
	if len(entries) == 0 {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	setLeave(entries)
	leave.all, leave.frames = make([]bool, len(leave.funcs)), 0
	w := stopTheWorld(0)
	forEachGRace(inG)
	startTheWorld(w)
	if leave.frames > maxFrames {
		return nil
	}
	var in []uintptr
	for i, f := range leave.funcs {
		if leave.all[i] {
			in = append(in, f.lo)
		}
	}
	return in
}

// maxDeep is how many frames MainStack returns.
const maxDeep = 1000

// MainStack returns the PCs of the frames of the main goroutine, the innermost
// first: where it goes on, or for a call, where that returns to. main is the
// entry of runtime.main, which its stack begins with. It returns nil if the
// goroutine has ended, or for a deeper stack than maxDeep.
func MainStack(main uintptr) []uintptr {
	mu.Lock()
	defer mu.Unlock()
	leave.main, leave.pcs = extent{main, end(main)}, make([]uintptr, 0, maxDeep)
	leave.looked, leave.whole = false, false
	w := stopTheWorld(0)
	forEachGRace(mainG)
	startTheWorld(w)
	if !leave.whole {
		return nil
	}
	return leave.pcs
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
	all    []bool  // for In: which of funcs goroutines are in
	frames int     // and how many it looked at
	u      unwinder

	main   extent    // for MainStack: runtime.main
	pcs    []uintptr // of the main goroutine
	looked bool      // at it
	whole  bool      // pcs are all until runtime.main
}

// at returns which of leave.funcs pc is in, or -1.
func at(pc uintptr) int {
	// The last function that starts at the PC or before it.
	i, j := 0, len(leave.funcs)
	for i < j {
		if m := int(uint(i+j) >> 1); leave.funcs[m].lo <= pc {
			i = m + 1
		} else {
			j = m
		}
	}
	if i > 0 && pc < leave.funcs[i-1].hi {
		return i - 1
	}
	return -1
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
		if i := at(last); i >= 0 {
			leave.in = leave.funcs[i].lo
			return
		}
	}
	if last < leave.bottom.lo || last >= leave.bottom.hi {
		leave.in = leave.funcs[0].lo // there may be more, so it could be any
	}
}

var inG = func(gp unsafe.Pointer) {
	if leave.frames > maxFrames || !hasStack(gp) {
		return
	}
	for unwinderInit(&leave.u, gp, unwindSilentErrors); leave.u.pc != 0 && leave.frames <= maxFrames; unwinderNext(&leave.u) {
		leave.frames++
		if i := at(leave.u.pc); i >= 0 && leave.u.pc != leave.funcs[i].lo {
			leave.all[i] = true
		}
	}
}

// The main goroutine is the first one that the runtime made. Once it has ended,
// another can take its place.
var mainG = func(gp unsafe.Pointer) {
	if leave.looked {
		return
	}
	leave.looked = true
	if !hasStack(gp) {
		return
	}
	for unwinderInit(&leave.u, gp, unwindSilentErrors); leave.u.pc != 0; unwinderNext(&leave.u) {
		if pc := leave.u.pc; leave.main.lo <= pc && pc < leave.main.hi {
			leave.whole = true
			return
		} else if len(leave.pcs) == cap(leave.pcs) {
			return
		} else {
			leave.pcs = append(leave.pcs, pc)
		}
	}
}

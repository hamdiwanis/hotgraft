package trampoline

import (
	"cmp"
	"errors"
	"slices"
	"time"
	"unsafe"
)

// A jump that covers more than one instruction of the old function is only
// safe if no goroutine is paused between those instructions: when it resumes
// it would run the middle of the jump as code. Stopping the world does not
// rule that out by itself. Goroutines stop at safe points, and the runtime
// can preempt a goroutine asynchronously at almost any instruction of a
// small leaf function, which has no stack-check prologue to make its first
// instructions unsafe points (runtime/preempt.go, isAsyncSafePoint).
//
// So when the jump covers an instruction boundary that may be a safe point,
// the patch is written only after checking, with the world stopped, that no
// goroutine would resume inside it. Otherwise the world is started again
// and the write retried a moment later. The same check keeps goroutines out
// of the old function's stack-growth stub when that is unsafe and the stub
// can't be changed (stub.go, reroute.go), and out of the whole function if a
// loop in it leads back to the bytes the jump replaces (findLoop).
//
// Jumps written together share the stop and one walk of the stacks. The
// redirects of a patch are written in one and the same stop, or a goroutine
// would run some of its new functions together with old ones: if a goroutine is
// in the way of one, all wait for the next stop. Changes of stubs (reroute.go)
// are each checked by themselves and don't hold up the others. A breakpoint in
// any of them does: it stays until someone clears it (original.go).

// Like stopTheWorld (stw.go), these need -ldflags=-checklinkname=0, which
// every hotgraft dev build uses.

//go:linkname forEachGRace runtime.forEachGRace
func forEachGRace(fn func(gp unsafe.Pointer))

//go:linkname gcallers runtime.gcallers
func gcallers(gp unsafe.Pointer, skip int, pcbuf []uintptr) int

// write is a change of code: b goes to addr, where want is now. A thunk has no
// want: nothing was there before.
type write struct {
	addr uintptr
	b    []byte
	want []byte
	g    guard
	all  bool // to be written in the same stop as the others that have it set
	left bool // and in one at which no goroutine is in a function of leave.funcs
	busy bool // a goroutine would resume at a PC that g lists, or that of one with all set
	done bool
}

// ready reports whether w can be written in this stop of the world.
func (w *write) ready() bool { return !w.done && !w.busy }

// guard lists the resume PCs at which no goroutine may be stopped while a
// jump is written. The zero guard checks nothing.
type guard struct {
	lo, hi   uintptr // inside the jump, or in the whole function: (lo+1, hi]
	slo, shi uintptr // in the old function's stack-growth stub: [slo, shi]
}

func (g guard) any() bool { return g.hi != 0 || g.shi != 0 }

// span is a range of resume PCs, both ends included, that w's guard lists.
type span struct {
	lo, hi uintptr
	w      *write
}

// spansOf returns what the guards of ws list, sorted. No two overlap: each
// function has one write at most, whose guard stays in that function. The end
// of one can be the entry of the next, where no span begins.
func spansOf(ws []*write) []span {
	var ss []span
	for _, w := range ws {
		// gcallers reports return addresses, and for a frame stopped by
		// asynchronous preemption the stopped PC plus one. Either way a value
		// in (lo+1, hi] is a goroutine that resumes inside the jump.
		in, stub := span{w.g.lo + 2, w.g.hi, w}, span{w.g.slo, w.g.shi, w}
		switch {
		case w.g.hi == 0 && w.g.shi == 0:
		case w.g.shi == 0:
			ss = append(ss, in)
		case w.g.hi == 0:
			ss = append(ss, stub)
		case in.lo <= stub.hi && stub.lo <= in.hi:
			ss = append(ss, span{min(in.lo, stub.lo), max(in.hi, stub.hi), w})
		default:
			ss = append(ss, in, stub)
		}
	}
	slices.SortFunc(ss, func(a, b span) int { return cmp.Compare(a.lo, b.lo) })
	return ss
}

// scan is used while the world is stopped. Nothing allocates then: its state
// and its function are created up front.
var scan struct {
	spans []span
	pcs   [32]uintptr
}

//go:linkname readgstatus runtime.readgstatus
func readgstatus(gp unsafe.Pointer) uint32

// Goroutine states (runtime/runtime2.go) that have no stack to walk: a g not
// yet set up, or one that exited, whose saved state is stale and whose stack
// may be freed. runtime/traceback.go skips them too.
const (
	gIdle      = 0
	gDead      = 6
	gDeadExtra = 11 // Go 1.26+: a dead g kept for a cgo callback thread
	gScan      = 0x1000
)

// hasStack reports whether gp is a goroutine other than this one with a stack
// that can be walked while the world is stopped.
func hasStack(gp unsafe.Pointer) bool {
	switch readgstatus(gp) &^ gScan {
	case gIdle, gDead, gDeadExtra:
		return false
	}
	// Skip this goroutine, the only one running: its saved state is stale.
	// A g starts with its stack bounds (runtime.g.stack), and this
	// function's own frame is on that stack.
	var here byte
	sp := uintptr(unsafe.Pointer(&here))
	bounds := (*[2]uintptr)(gp)
	return sp < bounds[0] || bounds[1] <= sp
}

var scanG = func(gp unsafe.Pointer) {
	if !hasStack(gp) {
		return
	}
	n := gcallers(gp, 0, scan.pcs[:])
	for _, pc := range scan.pcs[:n] {
		// The last span that starts at pc or before it.
		i, j := 0, len(scan.spans)
		for i < j {
			if m := int(uint(i+j) >> 1); scan.spans[m].lo <= pc {
				i = m + 1
			} else {
				j = m
			}
		}
		if i > 0 && pc <= scan.spans[i-1].hi {
			scan.spans[i-1].w.busy = true
		}
	}
}

// whenQuiet stops the world, and calls apply to write those of ws that are
// ready: all but the ones whose guard lists a PC at which a stopped goroutine
// would resume, and those that have to wait with them. It does so again until
// all are done, or apply fails. Before each time it looks at the bytes to
// replace, also at those of the writes that have to wait, and gives up if any
// are not what they should be. It also gives up, with a StillInError, if a
// goroutine is where write.left or setting.left does not allow it:
// RedirectAllLeft waits for that. Nothing in apply may allocate or enter the
// scheduler.
//
// If there are values to set (values.go), it waits until everything can be
// written in one stop, and writes them last: if apply fails, they stay.
func whenQuiet(ws []*write, apply func() verdict) error {
	scan.spans = spansOf(ws)
	defer func() { scan.spans = nil }()
	v, in := fine, uintptr(0)
	left := setting.left || slices.ContainsFunc(ws, func(w *write) bool { return w.left && !w.done })
	err := retry(func() bool {
		if setting.heap {
			waitForMark()
		}
		stop := stopTheWorld(0)
		for _, w := range ws {
			w.busy = false
		}
		if left {
			leave.in = 0
			forEachGRace(leaveG)
			if in = leave.in; in != 0 {
				startTheWorld(stop)
				return true
			}
		}
		if len(scan.spans) > 0 {
			forEachGRace(scanG)
		}
		wait := false
		for _, w := range ws {
			wait = wait || w.all && w.busy
		}
		ready, more := false, false
		for _, w := range ws {
			w.busy = w.busy || w.all && wait
			ready = ready || w.ready()
			more = more || w.busy && !w.done
			if !w.done && v == fine {
				v = look(w.addr, w.want)
			}
		}
		if setting.busy = false; len(setting.list) > 0 && v == fine {
			if more || !settable() {
				startTheWorld(stop)
				return false
			}
			if !expected() {
				startTheWorld(stop)
				return true
			}
		}
		if ready && v == fine {
			v = apply()
		}
		if v == fine {
			store()
		}
		startTheWorld(stop)
		return v != fine || !more
	})
	if ve := valueError(err); ve != nil {
		return ve
	}
	if err != nil {
		return err
	}
	if in != 0 {
		return &StillInError{in}
	}
	return v.err()
}

// errBusy is returned when goroutines kept being paused where the jump may not
// be written under them.
var errBusy = errors.New("trampoline: goroutines call the function so often, or loop in it so long, that one was always in the way")

// retry gives up after this long, but not before it made this many attempts:
// on a loaded system stopping the world takes a while.
const (
	patience = time.Second
	attempts = 200
)

// retry runs write until it reports that it wrote the code (true), sleeping
// briefly between attempts.
func retry(write func() bool) error {
	t0 := time.Now()
	for i := 1; !write(); i++ {
		if i >= attempts && time.Since(t0) > patience {
			return errBusy
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

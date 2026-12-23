package trampoline

import (
	"errors"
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
// can't be changed (stub.go, reroute.go).

// Like stopTheWorld (stw.go), these need -ldflags=-checklinkname=0, which
// every hotgraft dev build uses.

//go:linkname forEachGRace runtime.forEachGRace
func forEachGRace(fn func(gp unsafe.Pointer))

//go:linkname gcallers runtime.gcallers
func gcallers(gp unsafe.Pointer, skip int, pcbuf []uintptr) int

// scan is filled in while the world is stopped. It does not allocate: its
// state and its function are created up front.
var scan struct {
	guard
	busy bool
	pcs  [32]uintptr
}

// guard lists the resume PCs at which no goroutine may be stopped while a
// jump is written. The zero guard checks nothing.
type guard struct {
	lo, hi   uintptr // inside the jump: (lo+1, hi]
	slo, shi uintptr // in the old function's stack-growth stub: [slo, shi]
}

func (g guard) any() bool { return g.hi != 0 || g.shi != 0 }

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

var scanG = func(gp unsafe.Pointer) {
	if scan.busy {
		return
	}
	switch readgstatus(gp) &^ gScan {
	case gIdle, gDead, gDeadExtra:
		return
	}
	// Skip this goroutine, the only one running: its saved state is stale.
	// A g starts with its stack bounds (runtime.g.stack), and this
	// function's own frame is on that stack.
	var here byte
	sp := uintptr(unsafe.Pointer(&here))
	if bounds := (*[2]uintptr)(gp); bounds[0] <= sp && sp < bounds[1] {
		return
	}
	n := gcallers(gp, 0, scan.pcs[:])
	for _, pc := range scan.pcs[:n] {
		// gcallers reports return addresses, and for a frame stopped by
		// asynchronous preemption the stopped PC plus one. Either way a
		// value in (lo+1, hi] is a goroutine that resumes inside the jump.
		if pc > scan.lo+1 && pc <= scan.hi || pc >= scan.slo && pc <= scan.shi && scan.shi != 0 {
			scan.busy = true
			return
		}
	}
}

// busy reports whether a stopped goroutine would resume at a PC g lists. The
// world must be stopped.
func busy(g guard) bool {
	scan.guard, scan.busy = g, false
	forEachGRace(scanG)
	return scan.busy
}

// errBusy is returned when goroutines kept being paused where the jump may not
// be written under them.
var errBusy = errors.New("trampoline: goroutines call the function so often that one was always paused at its start")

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

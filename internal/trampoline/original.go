package trampoline

import (
	"errors"
	"runtime"
)

// A debugger sets a breakpoint by writing an instruction over the program's
// code (INT3, one byte, on amd64; BRK, four bytes, on arm64), and writes the
// old bytes back when the breakpoint is cleared. In the middle of a jump that
// was written meanwhile, they would send the next call anywhere. So nothing is
// replaced that isn't what hotgraft knows to be there: the code as it is in
// the program's file, or what it wrote there itself.

// HostCode returns the n bytes of the program's code at addr as they were
// before anything changed them in memory, or nil if it can't tell (for code
// that was loaded later, say). The agent sets it.
var HostCode = func(addr uintptr, n int) []byte { return nil }

// ErrBreakpoint means that nothing was written because a debugger has a
// breakpoint in the way.
var ErrBreakpoint = errors.New("trampoline: a debugger has a breakpoint in the bytes to replace")

var errChanged = errors.New("trampoline: something other than hotgraft changed the bytes to replace")

// original is what is kept of a function that is redirected.
type original struct {
	code    []byte // the function before any redirect, with the padding behind it
	head    []byte // its first bytes as they are now, but for breakpoints
	stub    stub
	hasStub bool
	moved   int // the stub ends in a thunk with this many bytes of the prologue
	loop    int // without a stub: where the function's first loop starts (findLoop)
	place

	thunk  pages   // that the hidden jump leads to, if there is one now
	thunks []pages // the function's space for thunks: that one and others
}

// place is where in a function the jump goes, and how.
type place struct {
	at   int    // the jump's offset
	undo []byte // instructions that undo those before it; nil at the entry
	hide hiding // of breakpoints that a debugger sets in it later
}

var originals = map[uintptr]*original{}

// maxPrologue is enough for the instructions a jump at the entry can cover.
const maxPrologue = 32

// originalOf returns what the function at entry was before any redirect.
func originalOf(entry uintptr) *original {
	o := originals[entry]
	if o == nil {
		o = newOriginal(entry)
		originals[entry] = o
	}
	return o
}

func newOriginal(entry uintptr) *original {
	o := &original{}
	n := int(funcEnd(entry) - entry)
	if o.code = HostCode(entry, n); o.code == nil {
		o.code = append(o.code, code(entry, n)...)
	}
	o.head = append(o.head, o.code[:min(n, maxPrologue)]...)
	if o.stub, o.hasStub = findStub(entry, o.code); !o.hasStub {
		o.loop = findLoop(o.code)
		o.place = placeOf(o.code)
	}
	return o
}

// guard lists where no goroutine may be stopped when a jump of n bytes is
// written into the function at entry, but for its stub.
func (o *original) guard(entry uintptr, n int) (g guard) {
	if !o.hasStub && o.at == 0 && o.loop < n {
		g.lo, g.hi = entry, entry+uintptr(len(o.code))
	} else if covers(o.head[o.at:], n) {
		g.lo = entry + uintptr(o.at)
		g.hi = g.lo + uintptr(n)
	}
	return g
}

// isEntry reports whether a function starts at addr. It does not ask the
// runtime for one that is known: that walks the list of loaded modules, and a
// function that was patched often has as many copies.
func isEntry(addr uintptr) bool { return originals[addr] != nil || inFunc(addr, addr) }

// Remember notes what the function at entry is, for a later redirect of it. It
// is for code that is not in the program's file, before a debugger can have
// changed it.
func Remember(entry uintptr) {
	mu.Lock()
	defer mu.Unlock()
	if isEntry(entry) {
		originalOf(entry)
	}
}

// Breakpoint reports whether a debugger has a breakpoint in the bytes that a
// redirect of the function at from replaces.
func Breakpoint(from uintptr) bool {
	mu.Lock()
	defer mu.Unlock()
	if !isEntry(from) {
		return false
	}
	o := originalOf(from)
	old := o.head[o.at:]
	near := min(int(o.hide.size()), len(old))
	return look(from+uintptr(o.at), old[:near]) == breakpoint
}

// verdict is what became of code that is to be replaced. It is a number, since
// nothing may allocate, or need a write barrier, while the world is stopped.
type verdict int

const (
	fine       verdict = iota
	breakpoint         // a debugger has a breakpoint in it
	changed            // it differs in another way
	torn               // a debugger changed it halfway, and it can't be put back
	failed             // the system refused; writeCode knows why
)

func (v verdict) err() error {
	switch v {
	case breakpoint:
		return ErrBreakpoint
	case changed:
		return errChanged
	case torn:
		return ErrNotUndone
	}
	return nil
}

// look reports whether the bytes at addr are want.
func look(addr uintptr, want []byte) verdict {
	switch now := code(addr, len(want)); {
	case string(now) == string(want):
		return fine
	case onlyBreakpoints(now, want):
		return breakpoint
	}
	return changed
}

// JumpError is an error of RedirectAll about one of the jumps.
type JumpError struct {
	From uintptr
	err  error
}

func (e *JumpError) Error() string {
	if f := runtime.FuncForPC(e.From); f != nil {
		return f.Name() + ": " + e.err.Error()
	}
	return e.err.Error()
}

func (e *JumpError) Unwrap() error { return e.err }

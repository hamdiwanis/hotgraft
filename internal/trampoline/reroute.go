package trampoline

import (
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

// Waiting until no goroutine is stopped in the old version's stub (stub.go)
// can take forever: stopping the world is itself what makes a goroutine that
// calls the function in a loop stop there. So the stub is changed first. The
// jump at its end, back to the entry, goes to a thunk instead:
//
//	the entry's first instructions, those the redirect will replace
//	jump to the instruction after them
//
// A goroutine stopped in the stub then finishes its call in the old version,
// which it was made to, with the registers that one needs. Until the entry is
// redirected the thunk does exactly what the entry does. No goroutine can be
// stopped in the thunk, which the runtime knows nothing about: the runtime
// stops one asynchronously only in functions it knows.

// original is what RedirectAddr keeps of a function it redirects.
type original struct {
	prologue []byte // the start of the function before any redirect
	stub     stub
	hasStub  bool
	moved    int // the stub ends in a thunk with this many bytes of the prologue
}

var (
	mu        sync.Mutex // held while redirecting
	originals = map[uintptr]*original{}
	thunks    []byte // what is left of the current page of thunks
)

// maxPrologue is enough for the instructions a jump at the entry can cover.
const maxPrologue = 32

// originalOf returns what the function at entry was before any redirect.
func originalOf(entry uintptr) *original {
	o := originals[entry]
	if o == nil {
		n := maxPrologue
		for !inFunc(entry, entry+uintptr(n)-1) {
			n--
		}
		o = &original{prologue: append([]byte(nil), code(entry, n)...)}
		o.stub, o.hasStub = findStub(entry)
		originals[entry] = o
	}
	return o
}

// reroute makes the stub of the function at entry end in a thunk, so that n
// bytes at the entry can be replaced. It returns false, and leaves the
// function as it is, if that can't be done.
func reroute(entry uintptr, o *original, n int) bool {
	if len(o.stub.reloads) > 0 {
		// The compilers so far reload all argument registers or none, so
		// a stub with reloads never lacks one.
		return false
	}
	const page, align = 16 << 10, 16
	if len(thunks) < 512 {
		p, err := mmap.Mmap(page)
		if err != nil {
			return false
		}
		for i := range p {
			p[i] = 0xCC
		}
		mmap.MakeThreadJITCodeExecutable(addrOf(p), len(p))
		thunks = p
	}
	at := addrOf(thunks)
	thunk, from, jump, moved := makeThunk(entry, o, n, at)
	if moved == 0 || len(thunk) > len(thunks) {
		return false
	}
	if _, err := writeCode(at, thunk, guard{}); err != nil {
		return false
	}
	thunks = thunks[(len(thunk)+align-1)&^(align-1):]
	var g guard
	if covers(from, len(jump)) {
		g.lo, g.hi = from, from+uintptr(len(jump))
	}
	if _, err := writeCode(from, jump, g); err != nil {
		return false
	}
	o.moved = moved
	return true
}

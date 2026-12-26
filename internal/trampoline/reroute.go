package trampoline

import (
	"slices"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

// Waiting until no goroutine is stopped in the old version's stub (stub.go)
// can take forever: stopping the world is itself what makes a goroutine that
// calls the function in a loop stop there. So the stub is changed first. It
// doesn't go back to the entry, but to a thunk:
//
//	the entry's first instructions, those the redirect will replace
//	jump to the instruction after them
//
// A goroutine stopped in the stub then finishes its call in the old version,
// which it was made to, with the registers that one needs. Until the entry is
// redirected the thunk does exactly what the entry does. No goroutine can be
// stopped in the thunk, which the runtime knows nothing about: the runtime
// stops one asynchronously only in functions it knows.

var (
	mu     sync.Mutex // held while redirecting
	thunks []byte     // what is left of the current page of thunks
)

// thunkSpace returns where the next thunk goes. There is enough space for any.
func thunkSpace() (uintptr, error) {
	const page, most = 16 << 10, 512
	if len(thunks) < most {
		p, err := mmap.Mmap(page)
		if err != nil {
			return 0, err
		}
		for i := range p {
			p[i] = 0xCC
		}
		mmap.MakeThreadJITCodeExecutable(addrOf(p), len(p))
		thunks = p
	}
	return addrOf(thunks), nil
}

// useThunk takes the space for thunk, and returns the write that puts it there.
// No goroutine is ever in the way of one, and nothing leads to it before the
// writes after it are made.
func useThunk(thunk []byte) *write {
	const align = 16
	w := &write{addr: addrOf(thunks), b: thunk}
	thunks = thunks[(len(thunk)+align-1)&^(align-1):]
	return w
}

// stubWrite is a change to an old function's stub that writeStubs is to make.
type stubWrite struct {
	o           *original
	moved       int
	thunk, jump *write
}

// reroute returns the change that makes the stub of the function at entry end
// in a thunk, so that n bytes at the entry can be replaced, or nil if that
// can't be done.
func reroute(entry uintptr, o *original, n int) *stubWrite {
	if len(o.stub.reloads) > 0 {
		// The compilers so far reload all argument registers or none, so
		// a stub with reloads never lacks one.
		return nil
	}
	at, err := thunkSpace()
	if err != nil {
		return nil
	}
	thunk, from, jump, moved := makeThunk(entry, o, n, at)
	if moved == 0 {
		return nil
	}
	old := o.code[from-entry:]
	r := &stubWrite{o: o, moved: moved, thunk: useThunk(thunk), jump: &write{addr: from, b: jump, want: old[:len(jump)]}}
	if o.stub.back != o.stub.lo {
		// A goroutine that is stopped behind the call goes on in the thunk,
		// but one that is behind the NOP there would go to the entry.
		r.jump.g.lo, r.jump.g.hi = o.stub.lo, o.stub.hi
	}
	return r
}

// writeStubs makes the changes. A stub that can't be changed stays as it is.
func writeStubs(rs []*stubWrite) {
	rs = slices.DeleteFunc(rs, func(r *stubWrite) bool { return look(r.jump.addr, r.jump.want) != fine })
	if len(rs) == 0 {
		return
	}
	// All thunks are written before the first jump to one is.
	var ts, js []*write
	for _, r := range rs {
		ts, js = append(ts, r.thunk), append(js, r.jump)
	}
	_, _ = writeCode(append(ts, js...))
	for _, r := range rs {
		if r.jump.done {
			r.o.moved = r.moved
		}
	}
}

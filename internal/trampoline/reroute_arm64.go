package trampoline

import "encoding/binary"

// loadGuard is the first instruction of a function that checks its stack:
// MOVD 16(g), R16. It works the same anywhere.
const loadGuard = 0xf9400b90

// makeThunk returns a thunk for the function at entry (see reroute.go), to be
// placed at at, and the jump to it that replaces the code at from, the end of
// the function's stub. It has the first moved bytes of the function; moved is 0
// if there is no thunk that has n or more. The near form of the redirect
// replaces one instruction. There is no thunk for the far form.
func makeThunk(entry uintptr, o *original, n int, at uintptr) (thunk []byte, from uintptr, jump []byte, moved int) {
	if n > 4 || len(o.prologue) < 8 || binary.LittleEndian.Uint32(o.prologue) != loadGuard {
		return nil, 0, nil, 0
	}
	back := jumpTo(at+4, entry+4)
	from = o.stub.hi - 4 // the stub's B
	jump = jumpTo(from, at)
	if len(back) != 4 || len(jump) != 4 {
		return nil, 0, nil, 0
	}
	return append(append(thunk, o.prologue[:4]...), back...), from, jump, 4
}

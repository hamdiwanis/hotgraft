package trampoline

import (
	"encoding/binary"

	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// makeThunk returns a thunk for the function at entry (see reroute.go), to be
// placed at at, and what replaces the code at from, in the function's stub. The
// thunk has the first moved bytes of the function; moved is 0 if there is no
// thunk that has n or more.
//
// A goroutine that is stopped in the stub goes on behind the stub's CALL. The
// jump there is often the 2-byte form, too short to reach the thunk, and there
// may be nothing behind it that a longer one could use. But the CALL has just
// the 5 bytes. So the jump to the thunk takes its place, and the one behind it
// leads there:
//
//	CALL runtime.morestack_noctxt      JMP thunk
//	JMP  entry                         JMP -2(PC)
//
// Until the entry is redirected, a goroutine without enough stack comes to the
// stub too, and has to get to runtime.morestack. The thunk checks the stack
// itself, as the entry does, and does the CALL's work then: the return address
// is still the one in the stub, which the runtime knows.
func makeThunk(entry uintptr, o *original, n int, at uintptr) (thunk []byte, from uintptr, jump []byte, moved int) {
	const size = 5 // JMP rel32, CALL rel32
	none := func() ([]byte, uintptr, []byte, int) { return nil, 0, nil, 0 }
	from = o.stub.lo - size
	call := o.code[from-entry:][:size]
	more := o.stub.lo + uintptr(int32(binary.LittleEndian.Uint32(call[1:])))
	// Without reloads there is nothing to spill before the call.
	if call[0] != 0xE8 || !onlyNOPs(o.code[o.stub.start-entry:from-entry]) {
		return none()
	}
	// The first instructions: those that the redirect touches, and all of the
	// check, or a branch behind it would lead back to the thunk forever.
	var checks []int // the ends of the branches to the stub, in thunk
	for last := false; moved < n || !last; {
		inst, err := x86asm.Decode(o.code[moved:], 64)
		if err != nil {
			return none()
		}
		b := o.code[moved : moved+inst.Len]
		moved += inst.Len
		if rel, isRel := inst.Args[0].(x86asm.Rel); isRel {
			// The branch to the stub: JLS or JCS, in the long form.
			var cc byte
			switch {
			case b[0]&0xF0 == 0x70:
				cc = b[0] & 0x0F
			case b[0] == 0x0F && b[1]&0xF0 == 0x80:
				cc = b[1] & 0x0F
			default:
				return none()
			}
			if entry+uintptr(moved)+uintptr(rel) != o.stub.start {
				return none()
			}
			thunk = append(thunk, 0x0F, 0x80|cc, 0, 0, 0, 0)
			checks = append(checks, len(thunk))
			last = cc == 6 // JLS. A huge frame has a JCS before it.
			continue
		}
		if !movable(inst) {
			return none()
		}
		thunk = append(thunk, b...)
	}
	add := func(to uintptr) bool {
		jmp := jumpTo(at+uintptr(len(thunk)), to)
		thunk = append(thunk, jmp...)
		return len(jmp) == size
	}
	if !add(entry + uintptr(moved)) {
		return none()
	}
	for _, end := range checks {
		binary.LittleEndian.PutUint32(thunk[end-4:], uint32(len(thunk)-end))
	}
	thunk = append(thunk, 0xFF, 0x35, size, 0, 0, 0) // PUSHQ size(PC), the address behind the jump
	if !add(more) {
		return none()
	}
	thunk = binary.LittleEndian.AppendUint64(thunk, uint64(o.stub.lo))
	if jump = jumpTo(from, at); len(jump) != size {
		return none()
	}
	return thunk, from, append(jump, 0xEB, 0xF9), moved // JMP to from
}

// onlyNOPs reports whether b has no instructions but NOPs.
func onlyNOPs(b []byte) bool {
	for len(b) > 0 {
		inst, err := x86asm.Decode(b, 64)
		if err != nil || inst.Op != x86asm.NOP {
			return false
		}
		b = b[inst.Len:]
	}
	return true
}

// movable reports whether an instruction does the same at another address.
func movable(inst x86asm.Inst) bool {
	switch inst.Op {
	case x86asm.CMP, x86asm.LEA, x86asm.MOV, x86asm.SUB:
	default:
		return false
	}
	for _, a := range inst.Args {
		if m, ok := a.(x86asm.Mem); ok && m.Base == x86asm.RIP {
			return false
		}
	}
	return true
}

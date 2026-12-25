package trampoline

import (
	"encoding/binary"

	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// makeThunk returns a thunk for the function at entry (see reroute.go), to be
// placed at at, and the jump to it that replaces the code at from, in the
// function's stub. The thunk has the first moved bytes of the function; moved
// is 0 if there is no thunk that has n or more.
//
// The stub's own jump is often the 2-byte form, too short to reach the thunk.
// The new one then also takes the padding after the function, if there is
// enough: functions start at multiples of 32, so there is nine times in ten.
// The loader leaves enough after all functions of a patch.
func makeThunk(entry uintptr, o *original, n int, at uintptr) (thunk []byte, from uintptr, jump []byte, moved int) {
	const size = 5 // JMP rel32
	none := func() ([]byte, uintptr, []byte, int) { return nil, 0, nil, 0 }
	from = o.stub.lo
	for at := o.stub.hi - entry; at < from+size-entry; at++ {
		if at >= uintptr(len(o.code)) || o.code[at] != 0xCC {
			return none()
		}
	}
	// The first instructions, as many as the redirect touches.
	for moved < n {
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
			to := int64(entry) + int64(moved) + int64(rel)
			off := to - (int64(at) + int64(len(thunk)) + 6)
			if off != int64(int32(off)) {
				return none()
			}
			thunk = binary.LittleEndian.AppendUint32(append(thunk, 0x0F, 0x80|cc), uint32(int32(off)))
			continue
		}
		if !movable(inst) {
			return none()
		}
		thunk = append(thunk, b...)
	}
	back := jumpTo(at+uintptr(len(thunk)), entry+uintptr(moved))
	jump = jumpTo(from, at)
	if len(back) != size || len(jump) != size {
		return none()
	}
	return append(thunk, back...), from, jump, moved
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

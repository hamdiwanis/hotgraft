package trampoline

import "encoding/binary"

// jumpTo encodes a jump from the instruction at from to to, a single
// PC-relative branch (4 bytes):
//
//	B to
//
// It is nil if to is more than 128 MiB away. A jump that leads further takes
// several instructions, and is not safe in place of a function's first ones: a
// goroutine in a loop that starts among them comes back to the middle of the
// jump, and one that is preempted there has another frame than the runtime
// takes it to have.
func jumpTo(from, to uintptr) []byte {
	off := int64(to) - int64(from)
	if off%4 != 0 || off < -(1<<27) || off >= 1<<27 {
		return nil
	}
	return binary.LittleEndian.AppendUint32(nil, 0x14000000|uint32(off/4)&0x3ffffff)
}

package trampoline

import "encoding/binary"

// jumpTo encodes a jump from the instruction at from to to.
//
// Within +-2 GiB it is a relative jump (5 bytes):
//
//	JMP rel32
//
// Otherwise an absolute jump that uses no register (14 bytes):
//
//	JMP [RIP+0]
//	.quad to
func jumpTo(from, to uintptr) []byte {
	off := int64(to) - int64(from+5)
	if off >= -(1<<31) && off < 1<<31 {
		return binary.LittleEndian.AppendUint32([]byte{0xE9}, uint32(int32(off)))
	}
	b := []byte{0xFF, 0x25, 0, 0, 0, 0}
	return binary.LittleEndian.AppendUint64(b, uint64(to))
}

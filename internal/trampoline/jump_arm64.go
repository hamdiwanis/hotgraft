package trampoline

import "encoding/binary"

// jumpTo encodes a jump from the instruction at from to to.
//
// Within +-128 MiB (always true inside one binary) it is a single
// PC-relative branch (4 bytes):
//
//	B to
//
// Otherwise it is an absolute jump (20 bytes):
//
//	MOVZ X16, #imm0
//	MOVK X16, #imm1, LSL #16
//	MOVK X16, #imm2, LSL #32
//	MOVK X16, #imm3, LSL #48
//	BR   X16
//
// X16 (IP0) is the intra-procedure-call scratch register; Go's own prologue
// clobbers it, so it is free at function entry.
func jumpTo(from, to uintptr) []byte {
	off := int64(to) - int64(from)
	if off%4 == 0 && off >= -(1<<27) && off < 1<<27 {
		return binary.LittleEndian.AppendUint32(nil, 0x14000000|uint32(off/4)&0x3ffffff)
	}
	const rd = 16
	b := make([]byte, 0, 20)
	for hw := uint32(0); hw < 4; hw++ {
		imm := uint32(uint64(to)>>(16*hw)) & 0xffff
		op := uint32(0xF2800000) // MOVK
		if hw == 0 {
			op = 0xD2800000 // MOVZ
		}
		b = binary.LittleEndian.AppendUint32(b, op|hw<<21|imm<<5|rd)
	}
	return binary.LittleEndian.AppendUint32(b, 0xD61F0000|rd<<5) // BR X16
}

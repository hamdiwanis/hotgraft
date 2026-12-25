package trampoline

import "unsafe"

// scanCode notes every address that the code in [start, end) may refer to: with
// ADRP, for the page, and the instruction after it, which adds the rest or has
// it as the offset of a load or store; or with ADR, or a load relative to the
// PC, which the linker puts there instead if the address is near. Which
// instruction follows ADRP is not looked at, only what its immediate operand
// would be as an offset of bytes, or of units of up to 16 bytes. Nothing stops a
// goroutine between the two: they use a register that the runtime clobbers, or
// form the whole address, which lookG sees. A debugger's breakpoint can hide any
// of these, so one counts as a reference to every variable. The compiler makes
// no such instruction.
func scanCode(start, end uintptr, u *use) {
	for p := start; p+4 <= end; p += 4 {
		in := *(*uint32)(unsafe.Pointer(p))
		switch {
		case in&0xFFE0001F == 0xD4200000: // BRK
			for i := range setting.list {
				u.refers(setting.list[i].Addr)
			}
		case in&0x9F000000 == 0x90000000: // ADRP
			if p+8 > end {
				continue
			}
			page := p&^0xFFF + uintptr(pcrel(in)<<12)
			low := uintptr(*(*uint32)(unsafe.Pointer(p + 4)) >> 10 & 0xFFF)
			for shift := range 5 {
				if o := low << shift; o < 0x1000 {
					u.refers(page + o)
				}
			}
		case in&0x9F000000 == 0x10000000: // ADR
			u.refers(p + uintptr(pcrel(in)))
		case in&0x3B000000 == 0x18000000: // LDR (literal)
			u.refers(p + uintptr(int64(int32(in<<8)>>13)<<2))
		}
	}
}

// pcrel is the immediate operand of ADR and ADRP.
func pcrel(in uint32) int64 {
	return int64(int32(in<<8)>>13)<<2 | int64(in>>29&3)
}

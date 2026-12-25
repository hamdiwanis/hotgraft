package trampoline

import "unsafe"

// scanCode notes every address that the code in [start, end) may refer to: with
// ADRP, for the page, and the instruction after it, which adds the rest or has
// it as the offset of a load or store; or with ADR, or a load relative to the
// PC, which the linker puts there instead if the address is near. If another
// instruction follows ADRP, its immediate operand counts as an offset of bytes
// and of units of up to 16 bytes. Nothing stops a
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
			next := *(*uint32)(unsafe.Pointer(p + 4))
			low, from, to := uintptr(next>>10&0xFFF), 0, 4
			switch {
			case next&0x7FC00000 == 0x11000000: // ADD (immediate)
				to = 0
			case next&0xFF800000 == 0x3D800000: // LDR, STR of 16 bytes
				from = 4
			case next&0x3B000000 == 0x39000000: // LDR, STR of 1<<size bytes
				from, to = int(next>>30), int(next>>30)
			}
			for shift := from; shift <= to; shift++ {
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

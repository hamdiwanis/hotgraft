package trampoline

import "encoding/binary"

// findStub locates the stack-growth stub of the function at entry, whose code
// is b (see stub.go). Go's arm64 prologue compares the stack pointer with the guard and
// branches (B.cond) to the stub, which reads:
//
//	MOVD R30, R3
//	MOVD R0, 8(RSP)  // spill the argument registers the function reads
//	BL   runtime.morestack_noctxt(SB)
//	MOVD 8(RSP), R0  // reload them
//	B    entry
func findStub(entry uintptr, b []byte) (s stub, ok bool) {
	word := func(pc uintptr) uint32 { return binary.LittleEndian.Uint32(b[pc-entry:]) }
	inside := func(pc uintptr) bool { return pc >= entry && pc-entry+4 <= uintptr(len(b)) }
	var start uintptr
	for pc := entry; pc < entry+8*4 && start == 0; pc += 4 {
		if !inside(pc) {
			return stub{}, false
		}
		switch w := word(pc); {
		case w&0xff000010 == 0x54000000: // B.cond: imm19 in bits 23..5
			start = uintptr(int64(pc) + int64(int32(w<<8)>>13)*4)
		case w&0x7c000000 == 0x14000000, w&0xfffffc1f == 0xd61f0000: // B, BL, BR
			return stub{}, false
		}
	}
	if start == 0 {
		return stub{}, false
	}
	for pc := start; pc < start+64*4; pc += 4 {
		if !inside(pc) {
			return stub{}, false
		}
		switch w := word(pc); {
		case w&0xfc000000 == 0x94000000: // BL
			if s.lo != 0 {
				return stub{}, false
			}
			s.lo = pc + 4
		case w&0xfc000000 == 0x14000000: // B: imm26
			if s.lo == 0 || uintptr(int64(pc)+int64(int32(w<<6)>>6)*4) != entry {
				return stub{}, false
			}
			s.start, s.back, s.hi = start, pc, pc+4
			return s, true
		case w&0xfffffc1f == 0xd65f0000: // RET
			return stub{}, false
		default:
			if s.lo != 0 {
				s.reloads = append(s.reloads, string(b[pc-entry:][:4]))
			}
		}
	}
	return stub{}, false
}

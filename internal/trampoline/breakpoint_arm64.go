package trampoline

import "encoding/binary"

// onlyBreakpoints reports whether now is want with nothing but breakpoints
// (BRK, whose operand differs between systems) in it.
func onlyBreakpoints(now, want []byte) bool {
	for i := 0; i+4 <= len(now); i += 4 {
		w := binary.LittleEndian.Uint32(now[i:])
		if w != binary.LittleEndian.Uint32(want[i:]) && w&0xffe0001f != 0xd4200000 {
			return false
		}
	}
	return true
}

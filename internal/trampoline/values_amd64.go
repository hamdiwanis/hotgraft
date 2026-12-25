package trampoline

import "unsafe"

// scanCode notes every address that the code in [start, end) may refer to. An
// instruction does so with a displacement from its end, its last bytes but for
// an immediate operand of 0, 1, 2 or 4 bytes, or with a whole address, which
// the loader writes if the displacement would not reach. Instructions are not
// told apart: any bytes that would be such a reference count as one. But the
// ModRM byte before a displacement has to say that it is one from the end of the
// instruction. Otherwise the last byte of LEAQ's opcode and ModRM and the first
// three of a short displacement would often be a reference to a large variable,
// and in a function that never returns that would be in the way for good. Code
// that has the address from memory has it in a register then, which lookG sees.
func scanCode(start, end uintptr, u *use) {
	for p := start; p+4 <= end; p++ {
		next := p + 4 + uintptr(int64(*(*int32)(unsafe.Pointer(p))))
		if next+4 >= setting.lo && next < setting.hi && p > start && *(*byte)(unsafe.Pointer(p - 1))&0xC7 == 0x05 {
			u.refers(next)
			u.refers(next + 1)
			u.refers(next + 2)
			u.refers(next + 4)
		}
		if p+8 <= end {
			if a := *(*uintptr)(unsafe.Pointer(p)); a >= setting.lo && a < setting.hi {
				u.refers(a)
			}
		}
	}
}

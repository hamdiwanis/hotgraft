package trampoline

import (
	"bytes"

	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// A debugger sets a breakpoint at the start of an instruction. If one started
// inside the jump that replaced it, INT3 there changes where the jump leads, as
// in a small function without a frame:
//
//	LEAQ  (AX)(BX*1), CX      48 8d 0c 18      e9 xx xx xx
//	IMULQ BX, CX              48 0f af cb      xx
//
// So such a jump has the byte INT3 there already, 0xCC. Then a breakpoint
// changes nothing, nor does clearing it: the debugger puts back what it found.
// Those bytes are part of the offset, so the jump leads to an address that has
// them, where a thunk jumps on to the new version (landing.go). All but the
// highest byte can be chosen: for one of the others, there is an address every
// 16 MiB or less. If an instruction started at the highest, or at the opcode, a
// prefix without effect moves the jump by a byte. (Compilers use it to align
// branches, and the Linux kernel to fill up a longer instruction.)
const (
	int3   = 0xCC
	prefix = 0x2E // CS segment override
)

// hiding is how the jump in a function is written so that no breakpoint
// changes it. The zero hiding is for a jump that needs nothing.
type hiding struct {
	prefixes int
	mask     uint32 // has 0xFF for each byte of the offset that has to be 0xCC
}

// hide returns the hiding for a jump at offset at of the function b, whose
// padding is part of b. No byte from offset free on may be part of the jump. ok
// is false if a breakpoint can change it still. So far only functions in assembly
// or C were found for which that is so.
func hide(b []byte, at, free int) (h hiding, ok bool) {
	const op, size = 1, 5 // of JMP rel32
	end := len(b)
	for end > at && b[end-1] == int3 {
		end--
	}
	var starts [16]bool // of instructions, from at
	for off := at; off < end && off-at < len(starts); {
		inst, err := x86asm.Decode(b[off:end], 64)
		if err != nil {
			return hiding{}, false
		}
		starts[off-at] = true
		off += inst.Len
	}
	// Up to 8 bytes can be written at once (store.go).
	for ; h.prefixes+size <= 8 && at+h.prefixes+size <= min(free, len(b)); h.prefixes++ {
		if h.prefixes > 0 && starts[h.prefixes] {
			break
		}
		if starts[h.prefixes+size-1] {
			continue
		}
		for i := range 3 {
			if starts[h.prefixes+op+i] {
				h.mask |= 0xFF << (8 * i)
			}
		}
		return h, true
	}
	return hiding{}, false
}

// size is the length of the jump.
func (h hiding) size() uintptr { return uintptr(h.prefixes) + 5 }

// jump encodes the jump from the instruction at from to to.
func (h hiding) jump(from, to uintptr) []byte {
	return append(bytes.Repeat([]byte{prefix}, h.prefixes), jumpTo(from+uintptr(h.prefixes), to)...)
}

// next returns the first address from lo on that a jump at from can lead to.
func (h hiding) next(from, lo uintptr) uintptr {
	from += h.size() // the offset counts from there
	off := uint64(lo - from)
	for i := 2; i >= 0; i-- {
		bits := 8 * i
		if h.mask>>bits&0xFF == 0 {
			continue
		}
		now := off >> bits & 0xFF
		if now == int3 {
			continue
		}
		// This byte goes up to 0xCC, and those below it start again.
		if now > int3 {
			off += 1 << (bits + 8)
			off = off>>(bits+8)<<(bits+8) | int3<<bits
			i = 3 // the carry can have changed a higher one
			continue
		}
		off = off>>(bits+8)<<(bits+8) | int3<<bits
	}
	return from + uintptr(off)
}

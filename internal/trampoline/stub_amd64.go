package trampoline

import "github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"

// findStub locates the stack-growth stub of the function at entry, whose code is
// b (see stub.go). Go's amd64 prologue compares the stack pointer with the guard
// and branches to the stub, which reads:
//
//	MOVQ AX, 8(SP)   // spill the argument registers the function reads
//	CALL runtime.morestack_noctxt(SB)
//	MOVQ 8(SP), AX   // reload them
//	JMP  entry
//
// Before the JMP there can be a NOP, so that it does not cross a 32-byte
// boundary, which some CPUs run slowly.
func findStub(entry uintptr, b []byte) (s stub, ok bool) {
	// The prologue's first conditional branch (JLS, or JCS for a huge
	// frame) goes to the stub. Anything else first, such as the jump an
	// earlier patch wrote over the entry, means there is no stub to find.
	var start uintptr
	pc := entry
	for i := 0; i < 6 && start == 0; i++ {
		inst, ok := decodeAt(b, pc-entry)
		if !ok {
			return stub{}, false
		}
		next := pc + uintptr(inst.Len)
		rel, isRel := inst.Args[0].(x86asm.Rel)
		switch {
		case inst.Op == x86asm.JMP || inst.Op == x86asm.CALL || inst.Op == x86asm.RET:
			return stub{}, false
		case isRel:
			start = uintptr(int64(next) + int64(rel))
		}
		pc = next
	}
	if start == 0 {
		return stub{}, false
	}
	pc = start
	for i := 0; i < 64; i++ {
		inst, ok := decodeAt(b, pc-entry)
		if !ok {
			return stub{}, false
		}
		next := pc + uintptr(inst.Len)
		switch inst.Op {
		case x86asm.CALL:
			if s.lo != 0 {
				return stub{}, false
			}
			s.lo = next
		case x86asm.JMP:
			rel, isRel := inst.Args[0].(x86asm.Rel)
			if !isRel || s.lo == 0 || uintptr(int64(next)+int64(rel)) != entry {
				return stub{}, false
			}
			s.start, s.back, s.hi = start, pc, next
			return s, true
		case x86asm.RET:
			return stub{}, false
		default:
			if s.lo != 0 && inst.Op != x86asm.NOP {
				s.reloads = append(s.reloads, string(b[pc-entry:next-entry]))
			}
		}
		pc = next
	}
	return stub{}, false
}

// decodeAt decodes the instruction at offset off of b.
func decodeAt(b []byte, off uintptr) (x86asm.Inst, bool) {
	if off >= uintptr(len(b)) {
		return x86asm.Inst{}, false
	}
	inst, err := x86asm.Decode(b[off:], 64)
	return inst, err == nil
}

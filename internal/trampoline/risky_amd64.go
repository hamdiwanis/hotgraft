package trampoline

import "github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"

// stackCheck is the first instruction of a Go function with a small frame,
// CMPQ SP, 16(R14). The branch after it is marked unsafe for preemption, so
// a jump of up to 6 bytes over the two is safe.
var stackCheck = []byte{0x49, 0x3b, 0x66, 0x10}

// covers reports whether a jump of n bytes at from replaces more than one
// instruction at a point where a goroutine may be paused (see quiesce.go).
func covers(from uintptr, n int) bool {
	b := code(from, n)
	if n <= 6 && string(b[:4]) == string(stackCheck) {
		return false
	}
	inst, err := x86asm.Decode(code(from, 16), 64)
	return err != nil || inst.Len < n
}

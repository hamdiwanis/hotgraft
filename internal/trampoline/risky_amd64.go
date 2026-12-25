package trampoline

import (
	"math"

	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// stackCheck is the first instruction of a Go function with a small frame,
// CMPQ SP, 16(R14). The branch after it is marked unsafe for preemption, so
// a jump of up to 6 bytes over the two is safe.
var stackCheck = []byte{0x49, 0x3b, 0x66, 0x10}

// covers reports whether a jump of n bytes over the code b replaces more than
// one instruction at a point where a goroutine may be paused (see quiesce.go).
func covers(b []byte, n int) bool {
	if n <= 6 && string(b[:4]) == string(stackCheck) {
		return false
	}
	inst, err := x86asm.Decode(b, 64)
	return err != nil || inst.Len < n
}

// findLoop returns the lowest offset in the function b, which has no stub, that
// a branch in it leads to, or a large number without one. A small function
// without a frame can begin with a loop:
//
//	JMP   2(PC)      // 2 bytes
//	DECQ  AX
//	TESTQ AX, AX
//	JGT   -2(PC)     // to the DECQ
//
// A goroutine in it comes back to the start, wherever it is stopped now.
func findLoop(b []byte) int {
	start, calls, lowest := false, false, math.MaxInt
	for off := 0; ; {
		inst, ok := decodeAt(b, uintptr(off))
		if !ok {
			break
		}
		off += inst.Len
		if inst.Op == x86asm.CALL {
			calls = true
		} else if rel, ok := inst.Args[0].(x86asm.Rel); ok {
			switch to := off + int(rel); {
			case to == 0:
				start = true
			case to > 0:
				lowest = min(lowest, to)
			}
		}
	}
	// With a call, the branch to the entry is that of a stub that findStub
	// does not know.
	if start && !calls {
		return 0
	}
	return lowest
}

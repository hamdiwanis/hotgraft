package trampoline

import "math"

// covers reports whether a jump of n bytes over the code b replaces more than
// one instruction (see quiesce.go). It never does: all are 4 bytes long, the
// jump as well.
func covers(b []byte, n int) bool { return false }

// findLoop returns the lowest offset in the function b that a branch in it
// leads to. The jump has no middle to come back to.
func findLoop(b []byte) int { return math.MaxInt }

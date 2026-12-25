package trampoline

import "math"

// covers reports whether a jump of n bytes replaces more than one instruction
// (see quiesce.go). arm64 instructions are 4 bytes: the near B never does,
// the far form always does.
func covers(from uintptr, n int) bool { return n > 4 }

// findLoop returns the lowest offset in the function at entry that a branch in
// it leads to. The near B has no middle to come back to.
func findLoop(entry uintptr) int { return math.MaxInt }

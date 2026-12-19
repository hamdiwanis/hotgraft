package trampoline

// covers reports whether a jump of n bytes replaces more than one instruction
// (see quiesce.go). arm64 instructions are 4 bytes: the near B never does,
// the far form always does.
func covers(from uintptr, n int) bool { return n > 4 }

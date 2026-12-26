package trampoline

// placeOf returns where the jump goes in the function b: at its entry. The B
// there is as long as any instruction, so a breakpoint can't be inside it.
func placeOf(b []byte) place { return place{} }

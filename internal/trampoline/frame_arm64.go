package trampoline

// pastFrame returns where the jump goes in the function b: at its entry. The B
// there is as long as any instruction, so a breakpoint can't be inside it.
func pastFrame(b []byte) (at int, undo []byte) { return 0, nil }

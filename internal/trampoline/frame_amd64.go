package trampoline

import "bytes"

// pastFrame returns where the jump goes in the function b, which has no stub:
// at offset at, behind the instructions that set up its frame. undo are
// instructions that take the frame down again. at is 0, and undo nil, if the
// jump has to go to the function's entry.
//
// A function without a stack check, a small one that calls nothing, starts with
//
//	PUSHQ BP
//	MOVQ  SP, BP
//	SUBQ  $24, SP    // if it has local variables
//
// A debugger's breakpoint on the function goes behind the first or the second
// of these. When it is set after a patch, the jump is already there, and INT3
// in the middle of a jump at the entry makes it lead anywhere: the next call
// crashes. Behind the frame, a breakpoint works before and after the patch, and
// setting or clearing it does no harm. The instruction there is nearly always
// longer than the jump, so that no other breakpoint can be inside it.
func pastFrame(b []byte) (at int, undo []byte) {
	const size = 5 // JMP rel32
	if !bytes.HasPrefix(b, []byte{0x55, 0x48, 0x89, 0xE5}) {
		return 0, nil
	}
	at = 4
	switch {
	case bytes.HasPrefix(b[at:], []byte{0x48, 0x83, 0xEC}): // SUBQ $8 bits, SP
		undo = append(undo, 0x48, 0x83, 0xC4, b[at+3])
		at += 4
	case bytes.HasPrefix(b[at:], []byte{0x48, 0x81, 0xEC}): // SUBQ $32 bits, SP
		undo = append(append(undo, 0x48, 0x81, 0xC4), b[at+3:at+7]...)
		at += 7
	}
	undo = append(undo, 0x5D) // POPQ BP
	if len(b) < at+size {
		return 0, nil
	}
	// A goroutine that comes back here in a loop is not at a call's start.
	free := true
	if _, all := branches(b, func(to int) { free = free && (to < at || to >= at+size) }); !all || !free {
		return 0, nil
	}
	return at, undo
}

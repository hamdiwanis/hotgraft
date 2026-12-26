package trampoline

import (
	"bytes"
	"math"
)

// placeOf returns where the jump goes in the function b, which has no stub.
//
// A function without a stack check, a small one that calls nothing, starts with
//
//	PUSHQ BP
//	MOVQ  SP, BP
//	SUBQ  $24, SP    // if it has local variables
//
// if it needs a frame. A debugger's breakpoint on the function goes behind the
// first or the second of these. When it is set after a patch, the jump is
// already there, and INT3 in the middle of a jump at the entry makes it lead
// anywhere: the next call crashes. So the jump goes behind the frame, to a thunk
// that takes the frame down again. There a breakpoint works before and after the
// patch, and setting or clearing it does no harm. If the function goes on with a
// loop, the jump goes behind the first instruction. If other instructions start
// inside it, or there is no frame, hide sees to breakpoints on those.
func placeOf(b []byte) place {
	const size = 5 // JMP rel32
	if !bytes.HasPrefix(b, []byte{0x55, 0x48, 0x89, 0xE5}) {
		h, _ := hide(b, 0, math.MaxInt)
		return place{hide: h} // guard sees to loops
	}
	at, undo := 4, []byte{0x5D} // POPQ BP
	switch {
	case bytes.HasPrefix(b[at:], []byte{0x48, 0x83, 0xEC}): // SUBQ $8 bits, SP
		undo = []byte{0x48, 0x83, 0xC4, b[at+3], 0x5D}
		at += 4
	case bytes.HasPrefix(b[at:], []byte{0x48, 0x81, 0xEC}): // SUBQ $32 bits, SP
		undo = append(append([]byte{0x48, 0x81, 0xC4}, b[at+3:at+7]...), 0x5D)
		at += 7
	}
	free := math.MaxInt // up to where no branch leads
	if _, all := branches(b, func(to int) { free = min(free, to) }); !all {
		free = min(free, at) // nothing goes back into the frame's instructions
	}
	// A goroutine that comes back in a loop is not at a call's start, so none
	// may lead into the jump.
	var second place
	for _, p := range []place{{at: at, undo: undo}, {at: 1, undo: []byte{0x5D}}} {
		if p.at+size > min(free, len(b)) {
			continue
		}
		var ok bool
		if p.hide, ok = hide(b, p.at, free); ok {
			return p
		}
		if second.undo == nil {
			second = p
		}
	}
	return second
}

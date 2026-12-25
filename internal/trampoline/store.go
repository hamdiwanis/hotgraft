package trampoline

import (
	"sync/atomic"
	"unsafe"
)

// storeAll writes those of ws that are ready, with the world stopped. If a
// debugger set a breakpoint in one since whenQuiet looked, it stops there: a
// debugger is another process, which can stop this one between any two
// instructions.
func storeAll(ws []*write) verdict {
	for _, w := range ws {
		if w.ready() {
			if v := swapCode(w.addr, w.want, w.b); v != fine {
				return v
			}
			w.done = true
		}
	}
	return fine
}

// swapCode replaces the code at addr with b if it is want, or in any case
// without want. Each word is compared and written by one instruction, so that a
// breakpoint is either seen or set in the new code, where clearing it does no
// harm. The short jumps are in one word, unless they cross a cache line. So a
// core running the function sees either the old or the new instruction, never
// half of each.
func swapCode(addr uintptr, want, b []byte) verdict {
	for n := 0; n < len(b); {
		start := wordAt(addr + uintptr(n))
		word, off := (*uint64)(unsafe.Pointer(start)), int(addr+uintptr(n)-start)
		size := min(8-off, len(b)-n)
		for {
			was := atomic.LoadUint64(word)
			now := was
			part := (*[8]byte)(unsafe.Pointer(&now))[off : off+size]
			if want != nil && string(part) != string(want[n:n+size]) {
				if n > 0 && swapCode(addr, b[:n], want[:n]) != fine {
					return torn
				}
				if v := look(addr, want); v != fine {
					return v
				}
				return breakpoint // cleared again meanwhile
			}
			copy(part, b[n:])
			if atomic.CompareAndSwapUint64(word, was, now) {
				break
			}
		}
		n += size
	}
	return fine
}

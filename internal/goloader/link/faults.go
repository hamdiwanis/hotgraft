package link

import (
	"runtime"
	"sync/atomic"
)

// hostTextEnd is where the program's own Go code ends, once catchFaults has
// changed firstmoduledata.etext.
var hostTextEnd uintptr

// inHostText reports whether p is in the program's own Go code.
func inHostText(p uintptr) bool {
	end := hostTextEnd
	if end == 0 {
		end = firstmoduledata.etext
	}
	return p >= firstmoduledata.text && p <= end
}

// catchFaults makes the runtime turn a fault in loaded code, which ends at
// end, into a panic, as it does in the program's own code: that is what a nil
// dereference is. On Windows its exception handler (runtime.isgoexception)
// asks only whether the code is between text and etext of the first module, and
// leaves all other faults to Windows, which ends the program. Loaded code is in
// the pool, in the BSS behind the program's code, so etext moves up to its end.
//
// Nothing else in the runtime minds: the table of functions has its own bounds
// (minpc, maxpc), and etext is there to check an offset, and to tell C code in
// a profile. But a fault in C code that is linked into the program, and so
// lies between the two, now counts as one of Go code. That ends the program as
// before, unless the C code handles such exceptions itself.
func catchFaults(end uintptr) {
	if runtime.GOOS != "windows" {
		return
	}
	if hostTextEnd == 0 {
		hostTextEnd = firstmoduledata.etext
	}
	if end > firstmoduledata.etext {
		atomic.StoreUintptr(&firstmoduledata.etext, end)
	}
}

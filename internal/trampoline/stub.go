package trampoline

import "runtime"

// A function's prologue checks for stack space and, when there is too little
// or the goroutine is asked to stop, branches to a stub at the function's end.
// The stub spills the argument registers the function reads, calls
// runtime.morestack, reloads them and jumps back to the entry. A goroutine
// stopped there (which is where the scheduler usually stops one calling a
// function in a loop) resumes after the call, with the other registers
// holding whatever the scheduler left in them.
//
// Once the entry jumps to a new version, that goroutine enters the new
// version with only the old version's registers reloaded. If the new version
// reads an argument the old one ignored, it gets garbage: on amd64 the
// address of the goroutine's own saved state, which the scheduler leaves in
// AX. So before such a redirect is written, no goroutine may be stopped in
// the old version's stub after its call (see quiesce.go).
//
// The stub reloads exactly the registers its function needs at entry, since
// anything else is lost across morestack. So the redirect is safe without
// that check when the new version's stub reloads nothing the old one does
// not.

// stub describes a function's stack-growth stub.
type stub struct {
	lo, hi  uintptr  // a goroutine resumes in [lo, hi] after the morestack call
	reloads []string // the reload instructions, as bytes
}

// stubGuard returns the resume PCs in from's stack-growth stub that make
// redirecting from to to unsafe, or 0, 0 if there are none.
func stubGuard(from, to uintptr) (lo, hi uintptr) {
	old, ok := findStub(from)
	if !ok {
		// No stub (a leaf without a stack check), or the entry was
		// already redirected, so no goroutine can get into the stub.
		return 0, 0
	}
	if cur, ok := findStub(to); ok && subset(cur.reloads, old.reloads) {
		return 0, 0
	}
	return old.lo, old.hi
}

func subset(a, b []string) bool {
	for _, x := range a {
		found := false
		for _, y := range b {
			found = found || x == y
		}
		if !found {
			return false
		}
	}
	return true
}

// inFunc reports whether pc lies in the function that starts at entry.
func inFunc(entry, pc uintptr) bool {
	f := runtime.FuncForPC(pc)
	return f != nil && f.Entry() == entry
}

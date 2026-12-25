package trampoline

// HasBreakpoint reports whether a debugger has a breakpoint anywhere in the
// function at entry, if that was not redirected yet. After a redirect the
// breakpoint stops the program no more.
func HasBreakpoint(entry uintptr) bool {
	mu.Lock()
	defer mu.Unlock()
	return isEntry(entry) && look(entry, originalOf(entry).code) == breakpoint
}

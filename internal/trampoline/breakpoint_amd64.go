package trampoline

// onlyBreakpoints reports whether now is want with nothing but breakpoints
// (INT3) in it.
func onlyBreakpoints(now, want []byte) bool {
	for i := range now {
		if now[i] != want[i] && now[i] != 0xCC {
			return false
		}
	}
	return true
}

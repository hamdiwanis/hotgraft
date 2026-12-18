package trampoline

// flushICache cleans the data cache and invalidates the instruction cache for
// [addr, addr+n) so other cores see the new instructions (icache_arm64.s).
//
//go:noescape
func flushICache(addr uintptr, n int)

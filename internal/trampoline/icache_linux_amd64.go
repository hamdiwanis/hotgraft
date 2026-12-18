package trampoline

// amd64 keeps instruction and data caches coherent.
func flushICache(addr uintptr, n int) {}

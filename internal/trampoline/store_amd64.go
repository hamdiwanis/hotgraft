package trampoline

// wordAt returns the address of 8 bytes, the first or a later one of which is
// at addr, that one instruction can compare and write. They can start anywhere,
// but not cross a cache line: that is slow, and some systems forbid it.
func wordAt(addr uintptr) uintptr { return min(addr, addr&^63+56) }

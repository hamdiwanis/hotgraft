package trampoline

// wordAt returns the address of 8 bytes, the first or a later one of which is
// at addr, that one instruction can compare and write.
func wordAt(addr uintptr) uintptr { return addr &^ 7 }

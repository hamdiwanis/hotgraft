package trampoline

// hiding is empty: the jump is one instruction, as long as any other, so none
// started inside it.
type hiding struct{ mask uint32 }

func (hiding) size() uintptr                 { return 4 }
func (hiding) jump(from, to uintptr) []byte  { return jumpTo(from, to) }
func (hiding) next(from, lo uintptr) uintptr { return lo }

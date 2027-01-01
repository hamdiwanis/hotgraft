//go:build !go1.26

package heap

// The offset of the field allspans in runtime.mheap_, and of xRegs in runtime.g,
// which has the vector registers of a goroutine that was preempted, and how much
// of them to look at. These are 0 before Go 1.26, which puts them on the stack.
const (
	allSpans  = 65864
	xRegs     = 0
	xRegsSize = 0
)

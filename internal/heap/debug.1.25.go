//go:build !go1.28

package heap

// debugMalloc is the offset of the field malloc in runtime.debug.
const debugMalloc = 27 * 4

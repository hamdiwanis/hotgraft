package agent

import (
	"slices"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A function whose signature changed is not redirected: the new one is another
// function, and the name is its from now on. Request.Closures has it as a
// closure without a successor (renumber). internal/diff/replace.go says when that
// is right. The part that only the process can tell is here: that no goroutine
// is left in the old code that calls the old function.

// patience is how long the callers of a replaced function have to return.
var patience = 500 * time.Millisecond

// copiesOf returns the entries of all versions of the functions in names, by
// the names the running code has.
func copiesOf(names map[string]string) map[uintptr]string {
	out := map[uintptr]string{}
	for name := range names {
		if addr, ok := hostSyms[name]; ok && !moved[name] {
			out[addr] = name
		}
		for _, addr := range loadedFuncs[name] {
			out[addr] = name
		}
	}
	return out
}

// left waits until no goroutine is in one of the functions at the entries that
// copies has. If one stays, it returns its name.
func left(copies map[uintptr]string) string {
	var entries []uintptr
	for addr := range copies {
		entries = append(entries, addr)
	}
	slices.Sort(entries)
	return copies[trampoline.WaitLeft(entries, patience)]
}

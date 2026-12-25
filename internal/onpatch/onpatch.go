// Package onpatch holds the functions that a program registered with package
// reload. The agent calls them (agent/callbacks.go); in a program built
// without it nothing does. Package reload imports this one instead of the
// agent, so that a normal build has nothing of the loader.
package onpatch

import (
	"slices"
	"sync"
)

// Patch is what a save changed in the program, by full name.
type Patch struct{ Funcs, Vars []string }

var (
	mu    sync.Mutex
	funcs []*func(Patch)
)

// Add registers f and returns a function that removes it.
func Add(f func(Patch)) (remove func()) {
	mu.Lock()
	defer mu.Unlock()
	p := &f
	funcs = append(funcs, p)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		funcs = slices.DeleteFunc(funcs, func(q *func(Patch)) bool { return q == p })
	}
}

// All returns the registered functions, in the order they were added.
func All() []func(Patch) {
	mu.Lock()
	defer mu.Unlock()
	var out []func(Patch)
	for _, p := range funcs {
		out = append(out, *p)
	}
	return out
}

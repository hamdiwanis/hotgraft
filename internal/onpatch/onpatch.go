// Package onpatch holds the functions that a program registered with package
// reload. The agent calls them (agent/callbacks.go); in a program built
// without it nothing does. Package reload imports this one instead of the
// agent, so that a normal build has nothing of the loader.
package onpatch

import (
	"slices"
	"sync"
)

var (
	mu    sync.Mutex
	funcs []*func([]string)
)

// Add registers f, which takes the names of the patched functions, and
// returns a function that removes it.
func Add(f func([]string)) (remove func()) {
	mu.Lock()
	defer mu.Unlock()
	p := &f
	funcs = append(funcs, p)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		funcs = slices.DeleteFunc(funcs, func(q *func([]string)) bool { return q == p })
	}
}

// All returns the registered functions, in the order they were added.
func All() []func([]string) {
	mu.Lock()
	defer mu.Unlock()
	var out []func([]string)
	for _, p := range funcs {
		out = append(out, *p)
	}
	return out
}

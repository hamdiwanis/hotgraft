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

// list is a list of functions to call.
type list[F any] struct {
	mu    sync.Mutex
	funcs []*F
}

func (l *list[F]) add(f F) (remove func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := &f
	l.funcs = append(l.funcs, p)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.funcs = slices.DeleteFunc(l.funcs, func(q *F) bool { return q == p })
	}
}

func (l *list[F]) all() []F {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []F
	for _, p := range l.funcs {
		out = append(out, *p)
	}
	return out
}

var (
	after  list[func(Patch)]
	before list[func()]
	embeds list[func([]string) bool]
)

// Add registers f to be called after a patch, and returns a function that
// removes it.
func Add(f func(Patch)) (remove func()) { return after.add(f) }

// All returns the functions registered with Add, in the order they were added.
func All() []func(Patch) { return after.all() }

// AddBefore registers f to be called before struct types change, and returns a
// function that removes it.
func AddBefore(f func()) (remove func()) { return before.add(f) }

// Before returns the functions registered with AddBefore, in that order.
func Before() []func() { return before.all() }

// AddEmbeds registers f to be called after a save changed embedded files, and
// returns a function that removes it. f can be nil.
func AddEmbeds(f func(files []string) bool) (remove func()) { return embeds.add(f) }

// Embeds returns the functions registered with AddEmbeds, in that order.
func Embeds() []func(files []string) bool { return embeds.all() }

package agent

import (
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/onpatch"

	// So that the program has the package before its own code imports it: a
	// patch that starts to use it finds its variables there.
	_ "github.com/hamdiwanis/hotgraft/reload"
)

// callbacks are the calls of the functions registered with reload.OnPatch.
var callbacks struct {
	mu      sync.Mutex
	pending []string // patched functions they have not been told about
	running bool
}

// patched calls the registered functions with funcs, without waiting for
// them. If they still run for an earlier patch, they are called once more
// when they are done, whatever the number of patches since.
func patched(funcs []string) {
	callbacks.mu.Lock()
	defer callbacks.mu.Unlock()
	callbacks.pending = append(callbacks.pending, funcs...)
	if !callbacks.running {
		callbacks.running = true
		go runCallbacks()
	}
}

func runCallbacks() {
	for {
		callbacks.mu.Lock()
		funcs := callbacks.pending
		callbacks.pending = nil
		if len(funcs) == 0 {
			callbacks.running = false
			callbacks.mu.Unlock()
			return
		}
		callbacks.mu.Unlock()
		slices.Sort(funcs)
		funcs = slices.Compact(funcs)
		for _, f := range onpatch.All() {
			// Each in its own goroutine: one that ends its goroutine
			// (runtime.Goexit) does not take the others with it.
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() {
					if r := recover(); r != nil {
						fmt.Fprintf(os.Stderr, "hotgraft: a function registered with reload.OnPatch panicked: %v\n%s", r, debug.Stack())
					}
				}()
				f(slices.Clone(funcs))
			}()
			<-done
		}
	}
}

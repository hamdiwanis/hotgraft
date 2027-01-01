package agent

import (
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/onpatch"

	// So that the program has the package before its own code imports it: a
	// patch that starts to use it finds its variables there.
	_ "github.com/hamdiwanis/hotgraft/reload"
)

// callbacks are the calls of the functions registered with reload.OnPatch.
var callbacks struct {
	mu      sync.Mutex
	pending onpatch.Patch // what they have not been told about
	running bool
}

// patched calls the registered functions with p, without waiting for
// them. If they still run for an earlier patch, they are called once more
// when they are done, whatever the number of patches since.
func patched(p onpatch.Patch) {
	callbacks.mu.Lock()
	defer callbacks.mu.Unlock()
	callbacks.pending.Funcs = append(callbacks.pending.Funcs, p.Funcs...)
	callbacks.pending.Vars = append(callbacks.pending.Vars, p.Vars...)
	if !callbacks.running {
		callbacks.running = true
		go runCallbacks()
	}
}

// embedLimit is how long the functions registered with reload.OnEmbedChange may
// take together. hgo waits for them.
var embedLimit = 10 * time.Second

// embedsChanged calls the functions registered with reload.OnEmbedChange with
// the files that changed, and returns why the program is not up to date, ""
// if it is. Those of OnPatch that still run for an earlier patch have made what
// they make of the old files, so it waits for them first.
func embedsChanged(files []string) (why string) {
	funcs := slices.DeleteFunc(onpatch.Embeds(), func(f func([]string) bool) bool { return f == nil })
	if len(funcs) == 0 {
		return ""
	}
	deadline := time.Now().Add(embedLimit)
	late := fmt.Sprintf(" took longer than %s", embedLimit)
	if !callbacksDone(deadline) {
		return "a function registered with reload.OnPatch" + late
	}
	const name = "a function registered with reload.OnEmbedChange"
	for _, f := range funcs {
		result := make(chan string, 1)
		go func() {
			said := name + " ended its goroutine"
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintf(os.Stderr, "hotgraft: %s panicked: %v\n%s", name, r, debug.Stack())
					said = name + " panicked"
				}
				result <- said
			}()
			if f(slices.Clone(files)) {
				said = ""
			} else {
				said = name + " returned false"
			}
		}()
		select {
		case why := <-result:
			if why != "" {
				return why
			}
		case <-time.After(time.Until(deadline)):
			return name + late
		}
	}
	return ""
}

// callbacksDone waits until the functions were called for all patches so far, or
// until a deadline if it is not zero. It reports whether they were.
func callbacksDone(deadline time.Time) bool {
	for {
		callbacks.mu.Lock()
		running := callbacks.running
		callbacks.mu.Unlock()
		if !running {
			return true
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

func runCallbacks() {
	for {
		callbacks.mu.Lock()
		p := callbacks.pending
		callbacks.pending = onpatch.Patch{}
		if len(p.Funcs)+len(p.Vars) == 0 {
			callbacks.running = false
			callbacks.mu.Unlock()
			return
		}
		callbacks.mu.Unlock()
		slices.Sort(p.Funcs)
		slices.Sort(p.Vars)
		p.Funcs, p.Vars = slices.Compact(p.Funcs), slices.Compact(p.Vars)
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
				f(onpatch.Patch{Funcs: slices.Clone(p.Funcs), Vars: slices.Clone(p.Vars)})
			}()
			<-done
		}
	}
}

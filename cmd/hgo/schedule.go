package main

import (
	"context"
	"errors"
	"slices"
	"time"
)

// task is the work for a package. cores says how many it may use. It ends early
// if ctx does.
type task func(ctx context.Context, cores int) error

// inOrder does the work for the packages in order, each of which comes after
// those it needs (deps). A package waits for these, and only for them: others
// are worked on at the same time, up to limit of them.
//
// begin is called once a package has all it needs and returns its task, or nil
// if there is nothing to do; end when the task is done. They are never called
// at the same time.
//
// After an error, only the packages before that one in order go on, since the
// error returned is that of the first in order: the same every time. The tasks
// of the others are ended.
//
// saved, if not nil, is asked again and again meanwhile which packages were
// saved since. If there are any, no more tasks begin, those for these packages
// are ended, and the error is errSaved.
func inOrder(ctx context.Context, limit int, order []string, deps map[string][]string, saved func() []string, begin func(pkg string) (task, error), end func(pkg string)) error {
	at := make(map[string]int, len(order))
	for i, pkg := range order {
		at[pkg] = i
	}
	waits, needed := make([]int, len(order)), make([][]int, len(order))
	var ready []int // packages that have what they need
	for i, pkg := range order {
		for _, d := range slices.Compact(slices.Sorted(slices.Values(deps[pkg]))) {
			if j, ok := at[d]; ok {
				waits[i]++
				needed[j] = append(needed[j], i)
			}
		}
		if waits[i] == 0 {
			ready = append(ready, i)
		}
	}
	left := len(order)
	done := func(i int) {
		left--
		for _, j := range needed[i] {
			if waits[j]--; waits[j] == 0 {
				ready = append(ready, j)
			}
		}
	}

	type result struct {
		i   int
		err error
	}
	results := make(chan result)
	running := map[int]context.CancelFunc{}
	tasks := map[int]task{}                 // that wait for a core
	failed, first := len(order), error(nil) // the first of the packages that failed
	fail := func(i int, err error) {
		if i >= failed {
			return
		}
		failed, first = i, err
		for j, cancel := range running {
			if i >= 0 && j > i { // after a save the others can be of use
				cancel()
			}
		}
	}
	var tick <-chan time.Time
	if saved != nil {
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		tick = t.C
	}
	for {
		for len(ready) > 0 {
			i := slices.Min(ready)
			ready = slices.DeleteFunc(ready, func(j int) bool { return j == i })
			if i > failed {
				continue
			}
			switch task, err := begin(order[i]); {
			case err != nil:
				fail(i, err)
			case task == nil:
				done(i)
			default:
				tasks[i] = task
			}
		}
		for len(running) < limit && len(tasks) > 0 {
			i := len(order)
			for j := range tasks {
				i = min(i, j)
			}
			task := tasks[i]
			if i > failed {
				clear(tasks)
				break
			}
			cores := max(1, limit/(len(running)+len(tasks)))
			delete(tasks, i)
			ctx, cancel := context.WithCancel(ctx)
			running[i] = cancel
			go func() { results <- result{i, task(ctx, cores)} }()
		}
		if len(running) == 0 {
			if first == nil && left > 0 {
				return errors.New("import cycle among the program's packages")
			}
			return first
		}
		select {
		case r := <-results:
			delete(running, r.i)
			if r.err != nil {
				fail(r.i, r.err)
				break
			}
			end(order[r.i])
			done(r.i)
		case <-tick:
			for _, pkg := range saved() {
				fail(-1, errSaved)
				if i, ok := at[pkg]; ok && running[i] != nil {
					running[i]()
				}
			}
		}
	}
}

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestInOrder(t *testing.T) {
	limit := 4
	deps := map[string][]string{"b": {"a"}, "c": {"a", "a"}, "d": {"b", "c"}, "f": {"e"}, "main": {"d", "f", "x"}, "x": {"none"}}
	order := strings.Fields("a b c d e f x main")
	type run struct {
		began, ended map[string]time.Duration
		cores        map[string]int
		most         int64
		took         time.Duration
		err          error
	}
	// Each task takes a second, or as long as took says.
	do := func(t *testing.T, took map[string]time.Duration, fails string, saved func() []string) (r run) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			r = run{map[string]time.Duration{}, map[string]time.Duration{}, map[string]int{}, 0, 0, nil}
			var mu sync.Mutex
			var now atomic.Int64
			r.err = inOrder(t.Context(), limit, order, deps, saved, func(p string) (task, error) {
				for _, d := range deps[p] {
					if _, ok := r.ended[d]; !ok && d != "x" && d != "none" {
						t.Errorf("%s begins before %s ends", p, d)
					}
				}
				if p == "x" {
					return nil, nil
				}
				return func(ctx context.Context, cores int) error {
					mu.Lock()
					r.began[p], r.cores[p] = time.Since(t0), cores
					r.most = max(r.most, now.Add(1))
					mu.Unlock()
					defer now.Add(-1)
					d, ok := took[p]
					if !ok {
						d = time.Second
					}
					select {
					case <-time.After(d):
					case <-ctx.Done():
						return ctx.Err()
					}
					if strings.Contains(fails, p) {
						return errors.New(p)
					}
					return nil
				}, nil
			}, func(p string) { r.ended[p] = time.Since(t0) })
			r.took = time.Since(t0)
		})
		return r
	}

	r := do(t, nil, "", nil)
	for _, p := range []string{"b", "c", "d", "f"} {
		delete(r.cores, p) // depends on which of the tasks before ends first
	}
	if want := map[string]int{"a": 2, "e": 2, "main": 4}; r.err != nil || r.most != 3 || !maps.Equal(r.cores, want) {
		t.Errorf("%v, %d at once, with the cores %v, want %v", r.err, r.most, r.cores, want)
	}
	if want := map[string]time.Duration{"a": 0, "e": 0, "b": time.Second, "c": time.Second, "f": time.Second, "d": 2 * time.Second, "main": 3 * time.Second}; !maps.Equal(r.began, want) {
		t.Errorf("began %v, want %v", r.began, want)
	}
	limit = 1
	if r := do(t, nil, "", nil); r.err != nil || r.most != 1 || r.ended["main"] != 7*time.Second {
		t.Errorf("one at a time: %v, %d at once, %v", r.err, r.most, r.ended)
	}
	limit = 4

	// The error is always that of the first in order, however long that takes.
	if r := do(t, map[string]time.Duration{"c": time.Minute}, "c e", nil); r.err == nil || r.err.Error() != "c" || len(r.began) != 4 {
		t.Errorf("c and e fail: %v, began %v", r.err, r.began)
	}
	// Those after it are not waited for.
	if r := do(t, map[string]time.Duration{"c": 5 * time.Second, "e": time.Hour}, "b", nil); r.err == nil || r.err.Error() != "b" || r.took != 2*time.Second {
		t.Errorf("b fails: %v after %v, want b after 2s", r.err, r.took)
	}

	// A save ends the task it is about; what else is under way goes on.
	n := 0
	r = do(t, map[string]time.Duration{"b": time.Minute, "c": 5 * time.Second}, "", func() []string {
		if n++; n < 40 {
			return nil
		}
		return []string{"b", "gone"}
	})
	if r.err != errSaved || r.ended["c"] != 6*time.Second || r.ended["b"] != 0 || r.began["d"] != 0 {
		t.Errorf("a save: %v, began %v, ended %v", r.err, r.began, r.ended)
	}

	deps["a"] = []string{"d"}
	if err := inOrder(t.Context(), limit, order, deps, nil, func(string) (task, error) { return nil, nil }, nil); err == nil || !strings.Contains(err.Error(), "import cycle") {
		t.Errorf("a cycle: %v", err)
	}
}

// Whatever the graph, a package's task begins when those it needs are through.
func TestInOrderMany(t *testing.T) {
	const n = 200
	var order []string
	deps := map[string][]string{}
	for i := range n {
		p := fmt.Sprint(i)
		for j := i / 2; j < i; j += 1 + i%7 {
			deps[p] = append(deps[p], fmt.Sprint(j))
		}
		order = append(order, p)
	}
	ended := map[string]bool{}
	err := inOrder(t.Context(), 4, order, deps, func() []string { return nil }, func(p string) (task, error) {
		if i := slices.IndexFunc(deps[p], func(d string) bool { return !ended[d] }); i >= 0 {
			return nil, fmt.Errorf("%s begins before %s ends", p, deps[p][i])
		}
		return func(context.Context, int) error { runtime.Gosched(); return nil }, nil
	}, func(p string) { ended[p] = true })
	if err != nil || len(ended) != n {
		t.Errorf("%v, %d ended", err, len(ended))
	}
}

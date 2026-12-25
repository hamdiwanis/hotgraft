package agent

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/onpatch"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
	"github.com/hamdiwanis/hotgraft/reload"
)

// next returns what ch gets, or fails if nothing comes.
func next[T any](t *testing.T, ch chan T) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(20 * time.Second):
		t.Fatal("no call")
	}
	return v
}

func TestCallbacks(t *testing.T) {
	calls := make(chan []string, 10)
	defer reload.OnPatch(func(p reload.Patch) { calls <- append([]string{testprog.Greet("x")}, p.Funcs...) })()

	// Only the last request of a save calls them, when its code is live.
	patch(t, "Greet", `"hello "`, `"bye "`)
	req := request(t, "Greet", `"hello "`, `"so long "`)
	req.Patched = []string{"main.b", "main.a"}
	apply(t, req)
	if got, want := next(t, calls), []string{"so long x", "main.a", "main.b"}; !slices.Equal(got, want) {
		t.Errorf("called with %q, want %q", got, want)
	}

	// One that fails does not.
	req = request(t, "Greet")
	req.Object, req.Patched = "missing.o", []string{"main.failed"}
	if resp := Apply(req); resp.OK {
		t.Error("patched with an object that does not exist")
	}
	patched(onpatch.Patch{Funcs: []string{"main.c"}})
	if got := next(t, calls); got[1] != "main.c" {
		t.Errorf("called after a patch that failed: %q", got)
	}
}

// Functions that panic or end their goroutine do not keep others from being
// called, and patches while they run are told in one more call.
func TestCallbacksFail(t *testing.T) {
	calls, hold := make(chan []string, 10), make(chan bool)
	defer reload.OnPatch(func(reload.Patch) { panic("a mistake in a callback, which this test makes") })()
	defer reload.OnPatch(func(reload.Patch) { runtime.Goexit() })()
	defer reload.OnPatch(func(p reload.Patch) { p.Funcs[0] = "mine" })()
	defer reload.OnPatch(func(p reload.Patch) { calls <- p.Funcs; <-hold })()
	for range 2 {
		patched(onpatch.Patch{Funcs: []string{"main.a"}})
		if got := next(t, calls); !slices.Equal(got, []string{"main.a"}) {
			t.Errorf("called with %q", got)
		}
		patched(onpatch.Patch{Funcs: []string{"main.c", "main.b"}})
		patched(onpatch.Patch{Funcs: []string{"main.b", "main.d"}})
		hold <- true
		if got := next(t, calls); !slices.Equal(got, []string{"main.b", "main.c", "main.d"}) {
			t.Errorf("then with %q", got)
		}
		hold <- true
	}
	select {
	case got := <-calls:
		t.Errorf("called once more with %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

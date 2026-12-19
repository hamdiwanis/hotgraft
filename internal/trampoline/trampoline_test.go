package trampoline

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

//go:noinline
func target(x int) int { return x + 1 }

//go:noinline
func replacement(x int) int { return x + 100 }

func TestRedirect(t *testing.T) {
	p, err := Redirect(target, replacement)
	_ = p
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("patched: %s", p.Info())
	os.Stderr.WriteString("calling target after patch\n")
	if got := target(1); got != 101 {
		t.Fatalf("target(1) = %d, want 101", got)
	}
	if err := p.Undo(); err != nil {
		t.Fatal(err)
	}
	if got := target(1); got != 2 {
		t.Fatalf("after undo target(1) = %d, want 2", got)
	}
}

type counter struct{ n int }

// value is a frameless leaf: on amd64 it has no stack-check prologue, so a
// goroutine can be preempted between its first instructions, inside the
// bytes a 5-byte jump replaces.
//
//go:noinline
func (c *counter) value() int { return c.n }

//go:noinline
func (c *counter) value2() int { return c.n + 1 }

// TestRedirectLeafUnderLoad flips a leaf function while goroutines spin on
// it. Before the goroutine check in quiesce.go this crashed amd64 within a
// few cycles (a goroutine resumed inside the new jump).
func TestRedirectLeafUnderLoad(t *testing.T) {
	c := &counter{n: 1}
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range max(1, min(runtime.GOMAXPROCS(0)-1, 4)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := 0
			for i := 0; !stop.Load(); i++ {
				for range 1000 {
					s += c.value()
				}
			}
			_ = s
		}()
	}
	defer func() { stop.Store(true); wg.Wait() }()
	for i := range 2000 {
		p, err := Redirect((*counter).value, (*counter).value2)
		if err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if err := p.Undo(); err != nil {
			t.Fatalf("cycle %d: undo: %v", i, err)
		}
	}
}

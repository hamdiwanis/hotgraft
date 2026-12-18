package trampoline

import (
	"os"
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

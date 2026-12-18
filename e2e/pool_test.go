//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// TestPoolFull caps the code pool at three pages and keeps patching: when the
// pool is full, hgo run must restart the program on its own (an empty pool)
// and patching must then go on as before.
func TestPoolFull(t *testing.T) {
	t.Setenv("HOTGRAFT_POOL_LIMIT", fmt.Sprint(3*16<<10))
	addr := freeAddr(t)
	s := Start(t, root, "./examples/server", addr, "-addr", addr)

	var verdicts []Verdict
	for i := 1; i <= 6; i++ {
		want := fmt.Sprintf("ok%d\n", i)
		s.Save([]Replace{{"util.go", `w.Write([]byte("ok\n"))`, fmt.Sprintf(`w.Write([]byte(%q))`, want)}}, false)
		v, detail := s.Verdict()
		verdicts = append(verdicts, v)
		if v != Patched && v != Restart {
			t.Fatalf("edit %d: %s %s", i, v, detail)
		}
		if got := s.Body("/health"); got != want {
			t.Fatalf("edit %d (%s): /health = %q, want %q", i, v, got, want)
		}
		s.Save([]Replace{{"util.go", `w.Write([]byte("ok\n"))`, fmt.Sprintf(`w.Write([]byte(%q))`, want)}}, true)
		if v, detail := s.Verdict(); v != Patched && v != Restart {
			t.Fatalf("revert %d: %s %s", i, v, detail)
		}
	}
	t.Logf("verdicts: %v", verdicts)
	if !strings.Contains(s.Log(), "code pool full") {
		t.Errorf("the pool never filled up")
	}
	if verdicts[len(verdicts)-1] != Patched {
		t.Errorf("patching did not resume after the restart")
	}
}

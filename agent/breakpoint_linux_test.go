package agent

import (
	"os"
	"runtime"
	"slices"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// breakAt sets a breakpoint the way a debugger does, and returns a function
// that clears it.
func breakAt(t *testing.T, addr uintptr) (clear func()) {
	t.Helper()
	bp := []byte{0xCC} // INT3
	if runtime.GOARCH == "arm64" {
		bp = []byte{0, 0, 0x20, 0xd4} // BRK #0
	}
	mem, err := os.OpenFile("/proc/self/mem", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	old := make([]byte, len(bp))
	if _, err := mem.ReadAt(old, int64(addr)); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.WriteAt(bp, int64(addr)); err != nil {
		t.Skip(err) // some kernels do not allow it
	}
	return func() {
		if _, err := mem.WriteAt(old, int64(addr)); err != nil {
			t.Fatal(err)
		}
		mem.Close()
	}
}

// A patch is refused as a whole, before anything is loaded, while a debugger
// has a breakpoint where one of its jumps goes: in the program's own function
// and in one that an earlier patch loaded.
func TestApplyBreakpoint(t *testing.T) {
	greet, count := progPkg+".Greet", progPkg+".Count"
	req := request(t, "Count Greet", `"hello "`, `"goodbye "`)
	if resp := Apply(request(t, "Greet")); !resp.OK { // reads the symbols
		t.Fatal(resp.Error)
	}
	copies := loadedFuncs[greet]
	for _, addr := range []uintptr{hostSyms[greet], copies[len(copies)-1]} {
		clear := breakAt(t, addr)
		n, counts := len(modules), len(loadedFuncs[count])
		for _, check := range []bool{false, true} {
			req.Check = check
			if resp := Apply(req); resp.OK || resp.NeedsRestart || !slices.Equal(resp.Breakpoints, []string{greet}) {
				t.Errorf("with a breakpoint in Greet: %+v", resp)
			}
		}
		if len(modules) != n || len(loadedFuncs[count]) != counts {
			t.Error("a refused patch was loaded")
		}
		clear()
		if got := testprog.Greet("x"); got != "hello x" {
			t.Fatalf("after the refused patch: %q", got)
		}
	}
	n := len(modules)
	if resp := Apply(req); !resp.OK || len(modules) != n { // Check is still set
		t.Errorf("only checking: %+v", resp)
	}
	req.Check = false
	apply(t, req)
	t.Cleanup(func() { apply(t, request(t, "Count Greet")) })
	if got := testprog.Greet("x"); got != "goodbye x" {
		t.Errorf("after clearing the breakpoint: %q", got)
	}
}

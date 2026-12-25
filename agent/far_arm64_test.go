package agent

import (
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// A patch that calls a function out of the reach of a branch is refused.
func TestApplyTooFar(t *testing.T) {
	patch(t, "Greet", `"hello "`, `"goodbye "`) // reads the symbols
	const callee = progPkg + ".leaf"
	near := hostSyms[callee]
	hostSyms[callee] = near + 300<<20
	defer func() { hostSyms[callee] = near }()
	resp := Apply(request(t, "Busy", "leaf() + 1", "leaf() + 2"))
	if resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, "the program is too large to patch on arm64: "+callee+" is 2") {
		t.Errorf("got %+v, want a restart", resp)
	}
	if got := testprog.Busy(testprog.NewBox(1)); got != 2 {
		t.Errorf("after a refused patch: %d, want 2", got)
	}
}

package agent

import (
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/heap"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A variable gets a new computed value only if the program has not changed the
// old one since main began: a fresh start would make the same change to the new
// value. So the agent looks at the memory of the program when all packages are
// initialized, and again when the value is about to go (internal/heap).

// began is what there was when main began. It is nil before that, or if that
// could not be found out.
var began atomic.Pointer[beginning]

type beginning struct {
	memory *heap.Snapshot
	dir    string
	env    []string
}

// lastModule is the only one, before there is a patch.
//
//go:linkname lastModule runtime.lastmoduledatap
var lastModule unsafe.Pointer

// atMain sees to it that began is set right before main starts.
func atMain() {
	goloader.HostModule(lastModule)
	if !goloader.AfterInit(noteBeginning) {
		noteBeginning()
	}
}

func noteBeginning() {
	memory, err := heap.TakeSnapshot(goloader.Variables(nil))
	if err != nil {
		return
	}
	dir, _ := os.Getwd()
	began.Store(&beginning{memory, dir, os.Environ()})
}

// zone returns TZ of the environment env, which package time looks at when it
// needs the local time zone for the first time.
func zone(env []string) []string {
	return slices.DeleteFunc(env, func(v string) bool { return !strings.HasPrefix(v, "TZ=") })
}

// elsewhere returns why what in computes would not come out as when the program
// started, "" if it would.
func (b *beginning) elsewhere(in proto.Init) string {
	dir, _ := os.Getwd()
	switch {
	case in.Dir && dir != b.dir:
		return "the program is in another working directory now"
	case in.Env && !slices.Equal(os.Environ(), b.env):
		return "the program has changed its environment variables"
	case in.Local && (!b.memory.Has(hostSyms["time.Local"], 8) || !slices.Equal(zone(os.Environ()), zone(slices.Clone(b.env)))):
		return "the program has set the local time zone"
	}
	return ""
}

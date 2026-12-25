package agent

import (
	"os"
	"runtime/debug"
	"sync/atomic"
	_ "unsafe" // go:linkname

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// crashFD is where debug.SetCrashOutput has its file; all ones without one.
//
//go:linkname crashFD runtime.crashFD
var crashFD uintptr

// crashOutput lets hgo run tell a crash from an exit with status 2: it makes
// the runtime write what it prints in a crash to a file of hgo's as well. The
// file has the name of this process's parent, so only what hgo itself started
// finds one, also after an exec, and not the children of that.
func crashOutput() {
	if atomic.LoadUintptr(&crashFD) != ^uintptr(0) {
		return // the program has its own; one that it sets later replaces hgo's
	}
	f, err := os.OpenFile(proto.CrashPath(os.Getppid()), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_ = debug.SetCrashOutput(f, debug.CrashOptions{}) // without it hgo ends with the program, as for any exit
}

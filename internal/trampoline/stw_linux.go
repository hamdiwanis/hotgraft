package trampoline

import (
	"syscall"
	_ "unsafe" // go:linkname
)

// Stopping the world while code is rewritten.
//
// x86 does not allow code to be changed while another core may be running it:
// even a single aligned store can be seen half-decoded by a core that had
// already fetched the old bytes (Intel SDM, "cross-modifying code"). CI on
// real amd64 hit exactly that: a worker calling the function being flipped
// jumped to the address in its first argument register. The documented way is
// to keep other cores out of the code while it changes and have each one
// serialize before running it again. Go can already do the first part: stop
// the world parks every goroutine at a safe point, and function prologues are
// never safe points, so no goroutine is paused inside the bytes being
// replaced. membarrier(SYNC_CORE) does the second.
//
// arm64 explicitly permits swapping one B instruction under a running core,
// so this is only required on amd64, but it is cheap and also used there.

type stwReason uint8

// worldStop mirrors runtime.worldStop (Go 1.22+).
type worldStop struct {
	reason           stwReason
	startedStopping  int64
	finishedStopping int64
	stoppingCPUTime  int64
}

//go:linkname stopTheWorld runtime.stopTheWorld
func stopTheWorld(reason stwReason) worldStop

//go:linkname startTheWorld runtime.startTheWorld
func startTheWorld(w worldStop)

const (
	membarrierPrivateExpeditedSyncCore         = 1 << 5
	membarrierRegisterPrivateExpeditedSyncCore = 1 << 6
)

// syncCoreOK is set once registration for membarrier SYNC_CORE succeeds
// (Linux 4.16+). Without it, stopping the world still keeps every core out of
// the code; returning from the kernel to resume is what serializes them then.
var syncCoreOK = func() bool {
	_, _, e := syscall.RawSyscall(sysMembarrier, membarrierRegisterPrivateExpeditedSyncCore, 0, 0)
	return e == 0
}()

func syncCores() {
	if syncCoreOK {
		syscall.RawSyscall(sysMembarrier, membarrierPrivateExpeditedSyncCore, 0, 0)
	}
}

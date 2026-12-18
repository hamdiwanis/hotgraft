package trampoline

import _ "unsafe" // go:linkname

// Stopping the world while code is rewritten (amd64 needs it; see
// stw_linux.go for why). Every goroutine is parked at a safe point, and
// function prologues are never safe points, so no goroutine is paused inside
// the bytes being replaced.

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

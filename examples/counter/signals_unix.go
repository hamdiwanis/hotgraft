//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// SIGUSR1 patches Render -> RenderV2, SIGUSR2 undoes it.
var patchSignal, undoSignal os.Signal = syscall.SIGUSR1, syscall.SIGUSR2

func notifySignals(c chan os.Signal) {
	signal.Notify(c, syscall.SIGUSR1, syscall.SIGUSR2, os.Interrupt, syscall.SIGTERM)
}

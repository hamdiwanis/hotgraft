package main

import (
	"os"
	"os/signal"
)

// Windows has no user signals: use -auto or -flip to patch.
var patchSignal, undoSignal os.Signal = noSignal{}, noSignal{}

type noSignal struct{}

func (noSignal) String() string { return "none" }
func (noSignal) Signal()        {}

func notifySignals(c chan os.Signal) {
	signal.Notify(c, os.Interrupt)
}

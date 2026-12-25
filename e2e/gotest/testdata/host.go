// Package host is put next to each program of $GOROOT/test and runs it: in a
// fresh start at once, under hgo when the save is patched.
package host

import (
	"os"
	"runtime"
	"time"
)

var (
	started bool
	patched bool // under hgo
	old     int  // line of a function that ran in its old version
)

// Main is all there is in main. program is what was in it.
func Main(program func()) {
	if started { // it calls main itself
		program()
		return
	}
	started = true
	if file := os.Getenv("GOTEST_PATCHED"); file != "" {
		os.Unsetenv("GOTEST_PATCHED") // some programs start others, or themselves
		print("@@READY\n")
		for {
			if _, err := os.Stat(file); err == nil {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		patched = true
	}
	go func() {
		for { // finds what the garbage collector was told wrong
			runtime.GC()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	print("@@START\n")
	program()
	if old != 0 {
		print("the old version of the function in line ", old, " ran after the patch\n")
	}
	print("@@END\n")
	os.Exit(0)
}

// Old is called first in every function of the version before the save. It
// needs next to no stack, since some programs measure that.
//
//go:nosplit
func Old(line int) {
	if patched {
		old = line
	}
}

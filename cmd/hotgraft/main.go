// Command hotgraft patches function bodies into a running Go program.
//
//	hotgraft run [-go GO] DIR [ARGS...]
//	    Build the main package in DIR in dev mode, run it, and patch changed
//	    functions into it whenever a .go file in DIR is saved.
//
//	hotgraft patch -pid PID [-funcs pkg.F,...] [-go GO] DIR
//	    Compile the package in DIR once and patch it into process PID. Without
//	    -funcs, changed functions are found by comparing with the last object
//	    patched into that process.
//
// The program must import github.com/hamdiwanis/hotgraft/agent and, for
// patch, be built with -gcflags=all=-l -ldflags=-checklinkname=0.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runCmd(os.Args[2:])
	case "patch":
		err = patchCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hotgraft:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  hotgraft run [-go GO] DIR [ARGS...]
  hotgraft patch -pid PID [-funcs pkg.F,...] [-go GO] DIR`)
	os.Exit(2)
}

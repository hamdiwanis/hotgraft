// Command hgo (hotgraft) patches function bodies into a running Go program.
//
//	hgo run [-go GO] DIR [ARGS...]
//	    Build the main package in DIR in dev mode, run it, and patch changed
//	    functions into it whenever a .go file in DIR is saved.
//
//	hgo patch -pid PID [-funcs pkg.F,...] [-go GO] DIR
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
	"runtime/debug"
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
	case "version", "-version", "--version":
		fmt.Println("hgo", version())
		return
	case "help", "-h", "-help", "--help":
		usage()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hgo:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `hgo: hot reload for Go programs (https://github.com/hamdiwanis/hotgraft)

usage:
  hgo run [-go GO] [-tags T] [-ldflags F] [-poll D] PKG [ARGS...]
        build, run and hot-patch PKG; files are checked every D (default 20ms)
  hgo patch -pid PID [-funcs pkg.F,...] [-go GO] PKG
        patch a running program once
  hgo version
        print the version

Run "hgo run -h" or "hgo patch -h" for every flag.`)
	os.Exit(2)
}

// version is the module version hgo was installed at ("devel" when built
// from a checkout).
func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "devel"
}

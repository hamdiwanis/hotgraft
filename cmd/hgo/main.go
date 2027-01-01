// Command hgo (hotgraft) patches function bodies into a running Go program.
//
//	hgo run [-go GO] [-debug] [-poll D] [-on-patch CMD] [-json] [-v] [build flags] PKG [ARGS...]
//	    Build the main package PKG (a directory or import path) in dev mode,
//	    run it with ARGS, and patch changed functions into it whenever a .go
//	    file of one of its module's packages is saved. Changes that cannot be
//	    patched restart it. hgo exits with the program's exit code. The build
//	    flags are those of go build; what hgo cannot do, it refuses.
//
//	hgo test [flags] [PKG] [flags] [-args ARGS...]
//	    Run the tests of the package PKG as go test does, and again after each
//	    save that changes what they run. The test process stays: it is patched
//	    between the runs, and what TestMain made is still there.
//
//	hgo patch -pid PID [-funcs pkg.F,...] [-go GO] [-debug] [-v] DIR
//	    Compile the package in DIR once and patch it into process PID. Without
//	    -funcs, changed functions are found by comparing with the last object
//	    patched into that process.
//
//	hgo restart [DIR|PID]
//	    Make an hgo run build its program and start it again.
//
// hgo run adds the agent to the program's dev build itself. For hgo patch,
// the program must import github.com/hamdiwanis/hotgraft/agent and be built
// with -gcflags=all=-l -ldflags=-checklinkname=0. With -debug the program and
// the patches are built without optimizations (-gcflags='all=-N -l').
package main

import (
	"errors"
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
	case "test":
		err = testCmd(os.Args[2:])
	case "patch":
		err = patchCmd(os.Args[2:])
	case "restart":
		err = restartCmd(os.Args[2:])
	case "version", "-version", "--version":
		fmt.Println("hgo", version())
		return
	case "help", "-h", "-help", "--help":
		usage()
	default:
		usage()
	}
	var code exitCode
	switch {
	case err == nil:
	case errors.As(err, &code) && err == error(code):
		os.Exit(int(code)) // the program's exit code; it has said why
	case errors.As(err, &code):
		failed(err)
		os.Exit(int(code))
	default:
		failed(err)
		os.Exit(1)
	}
}

func usage() {
	b := func(s string) string { return paint(cBold, s) }
	fmt.Fprintf(os.Stderr, `%s: hot reload for Go programs

%s
  hgo run [flags] PKG [ARGS...]     build and run PKG, patching it on every save
  hgo test [flags] [PKG]            run the tests of PKG, again on every save
  hgo patch -pid PID [flags] PKG    patch a running program once
  hgo restart [DIR|PID]             build and start the program of an hgo run again
  hgo version                       print the version

%s
  -go GO          go command used to build and patch (default "go")
  -struct-fields  patch changed struct fields if no old value is in use (default true)
  -live-embeds    put changed //go:embed files into the running program
  -debug          turn off optimizations, for use with a debugger
  -poll D         how often to check files for changes (default 20ms)
  -on-patch CMD   shell command to run after each save that is live
  -json           write events to standard output, one JSON object per line
  -v              print timings, loaded packages and code pool use
  -tags, -ldflags, -mod, -trimpath, -C and others, as for go build

Run "hgo run -h", "hgo test -h" or "hgo patch -h" for every flag.
Docs: https://github.com/hamdiwanis/hotgraft
`, b("hgo"), b("Usage:"), b("Flags for run:"))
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

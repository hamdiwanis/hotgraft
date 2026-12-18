// Command hotgraft patches function bodies into a running Go program.
//
// Spike usage:
//
//	hotgraft patch -pid PID -funcs main.Render [-go go1.25.14] ./examples/counter
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "patch" {
		fmt.Fprintln(os.Stderr, "usage: hotgraft patch -pid PID -funcs pkg.Func[,pkg.Func] [-go GO] DIR")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	pid := fs.Int("pid", 0, "process id of the running program")
	funcs := fs.String("funcs", "", "comma-separated functions to patch, e.g. main.Render")
	goBin := fs.String("go", "go", "go command; must be the toolchain the program was built with")
	_ = fs.Parse(os.Args[2:])
	if *pid == 0 || *funcs == "" || fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}
	if err := patch(*pid, strings.Split(*funcs, ","), *goBin, fs.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "hotgraft:", err)
		os.Exit(1)
	}
}

func patch(pid int, funcs []string, goBin, dir string) error {
	t0 := time.Now()
	out := filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-%d-%d", pid, t0.UnixNano()))
	res, err := build.Compile(goBin, dir, out)
	if err != nil {
		return err
	}
	tCompile := time.Since(t0)

	c, err := net.Dial("unix", proto.SocketPath(pid))
	if err != nil {
		return fmt.Errorf("connect to agent: %w", err)
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(proto.Request{Object: res.Object, PkgPath: res.PkgPath, Funcs: funcs}); err != nil {
		return err
	}
	var resp proto.Response
	if err := json.NewDecoder(c).Decode(&resp); err != nil {
		return fmt.Errorf("read agent response: %w", err)
	}
	for _, s := range resp.Steps {
		fmt.Println("  agent", s)
	}
	if !resp.OK {
		return fmt.Errorf("agent: %s", resp.Error)
	}
	fmt.Printf("patched %s: compile %v, apply %v, total %v\n",
		strings.Join(funcs, ","), tCompile.Round(time.Millisecond),
		(time.Duration(resp.Micros) * time.Microsecond).Round(time.Microsecond), time.Since(t0).Round(time.Millisecond))
	return nil
}

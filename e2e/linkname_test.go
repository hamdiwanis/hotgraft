//go:build e2e && !windows

package e2e

import "testing"

// TestLinkname uses functions of the runtime that the program was linked
// without, and that have the name of another package: to start a program, to
// hear of a signal, to set the collector's target.
func TestLinkname(t *testing.T) {
	const imports = `	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"`
	const decls = `
var _ = []any{exec.ErrNotFound, os.Args, signal.Stop, runtime.GC, debug.Stack, sync.NewCond, syscall.Getpid, time.Now}

var byID = map[int32]string{1: "a", 2: "b"}
`
	const run = `
// run starts programs while others allocate and collect.
func run() string {
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for range 4 {
		wg.Go(func() {
			for i := range 10 {
				out, err := exec.Command("echo", fmt.Sprint("hi", i)).CombinedOutput()
				if err == nil && string(out) != fmt.Sprintf("hi%d\n", i) {
					err = fmt.Errorf("got %q", out)
				}
				if err != nil {
					errs <- err
				}
				runtime.GC()
			}
		})
	}
	wg.Wait()
	select {
	case err := <-errs:
		return err.Error()
	default:
		return "ran"
	}
}
`
	const drop = `
func drop() string {
	delete(byID, 1)
	return fmt.Sprint(byID)
}
`
	const percent = `
func percent() string {
	old := debug.SetGCPercent(-1)
	return fmt.Sprint(debug.SetGCPercent(old))
}
`
	prog := func(value, more string) map[string]string {
		return map[string]string{"main.go": serve(imports, value, decls+more)}
	}
	s := startOne(t, prog("len(byID)", ""))
	step(t, s, "start a program", prog("run()", run), Patched, "ran")
	step(t, s, "a signal", prog("hear()", run+hear), Patched, "user defined signal 1")
	step(t, s, "again", prog("run(), hear()", run+hear), Patched, "ran user defined signal 1")
	step(t, s, "a map", prog("drop()", run+hear+drop), Patched, "map[2:b]")
	step(t, s, "the collector", prog("percent()", run+hear+drop+percent), Patched, "-1")
}

// TestLinknameInit makes a patch the first to import such a package. The names
// that the runtime has for it don't mean that its init ran, which os/signal
// needs to pass on any signal.
func TestLinknameInit(t *testing.T) {
	s := startOne(t, map[string]string{"main.go": serve("", `"v1"`, "")})
	step(t, s, "a signal", map[string]string{"main.go": serve("\t\"os/signal\"\n\t\"syscall\"\n\t\"time\"", "hear()", hear)}, Patched, "user defined signal 1")
}

// hear waits for a signal that it sends itself.
const hear = `
func hear() string {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGUSR1)
	defer signal.Stop(c)
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		return err.Error()
	}
	select {
	case s := <-c:
		return s.String()
	case <-time.After(10 * time.Second):
		return "nothing"
	}
}
`

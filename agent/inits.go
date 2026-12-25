package agent

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A new variable whose initial value has to be computed gets it when its patch
// is loaded, before any new code can run: hgo adds a function to the package
// that does what the package's init does at startup (internal/diff/inits.go).

// initLimit is how long the functions of a request may take together. The
// program goes on meanwhile, but its new code does not take effect.
var initLimit = 10 * time.Second

// runInits calls the functions of inits in mod, one after the other, in a
// goroutine of their own.
func runInits(mod *goloader.CodeModule, inits []proto.Init) error {
	entries := make([]uintptr, len(inits))
	for i, in := range inits {
		if entries[i] = mod.Syms[in.Func]; entries[i] == 0 {
			return fmt.Errorf("%s: missing from loaded module", in.Func)
		}
	}
	current := make(chan string, len(inits))
	failed := make(chan string, 1)
	go func() {
		how := "ended its goroutine"
		defer func() {
			if r := recover(); r != nil {
				how = fmt.Sprintf("panicked (%v)", r)
				fmt.Fprintf(os.Stderr, "hotgraft: the initial value of a new variable panicked: %v\n%s", r, debug.Stack())
			}
			failed <- how
		}()
		for i, in := range inits {
			current <- strings.Join(in.Vars, ", ")
			f := &entries[i] // a function value points to where the code's address is
			(*(*func())(unsafe.Pointer(&f)))()
		}
		how = ""
	}()
	how := ""
	select {
	case how = <-failed:
	case <-time.After(initLimit):
		how = fmt.Sprintf("took longer than %v", initLimit)
	}
	if how == "" {
		return nil
	}
	name := ""
	for len(current) > 0 {
		name = <-current // the last is the one that did not return
	}
	return fmt.Errorf("new global set by init, which %s: %s", how, name)
}

// checkInits returns the variables that inits set, and the names under which
// later patches know the functions that belong to inits, "" for those they
// don't. It returns an error if the program has one of the variables, or has
// changed what they are computed from.
func checkInits(inits []proto.Init) (made []string, names map[string]string, err error) {
	names = map[string]string{}
	types := goloader.HostTypes(shared)
	for _, in := range inits {
		made = append(made, in.Vars...)
		names[in.Func] = ""
		for name, as := range in.Closures {
			names[name] = as
		}
		for _, v := range in.Vars {
			if variable(v) != 0 {
				return nil, nil, fmt.Errorf("new global set by init, but the program has it: %s", v)
			}
		}
		for _, v := range in.Reads {
			addr := variable(v.Name)
			if addr == 0 {
				continue // it is loaded as it is in the source
			}
			if o, err := oldValue(v, addr, types); err != nil || !o.holds() {
				return nil, nil, fmt.Errorf("new global set by init, and it uses %s, which no longer has the value in the source: %s", v.Name, strings.Join(in.Vars, ", "))
			}
		}
	}
	return made, names, nil
}

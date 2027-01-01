package agent

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A new variable whose initial value has to be computed gets it when its patch
// is loaded, before any new code can run: hgo adds a function to the package
// that does what the package's init does at startup (internal/diff/inits.go).
//
// A variable that the program has can get another computed value like that
// (internal/diff/again.go). The program runs meanwhile, so the functions work
// on a copy of the variable, in the patch's module. All copies go to their
// variables in the stop of the world in which the patch takes effect.

// initLimit is how long the functions of a request may take together. The
// program goes on meanwhile, but its new code does not take effect.
var initLimit = 10 * time.Second

// runInits calls the functions of inits in mod, one after the other, in a
// goroutine of their own. Neither new nor old code of the program has access to
// what they set.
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
				fmt.Fprintf(os.Stderr, "hotgraft: the initial value of a variable panicked: %v\n%s", r, debug.Stack())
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
	for _, in := range inits {
		if len(in.Again) > 0 && strings.Join(in.Vars, ", ") == name {
			return fmt.Errorf("initial value changed, and computing the new one %s: %s", how, name)
		}
	}
	return fmt.Errorf("new global set by init, which %s: %s", how, name)
}

// againVars returns the variables that the program has among those that inits
// compute again. The linker may have left out others.
func againVars(inits []proto.Init) (vars []proto.Again, names []string) {
	for _, in := range inits {
		for _, a := range in.Again {
			if variable(a.Name) != 0 {
				vars, names = append(vars, a), append(names, a.Name)
			}
		}
	}
	return vars, names
}

// errorTypes are the types of what errors.New and fmt.Errorf return. Their
// methods read one field each.
var errorTypes = []reflect.Type{reflect.TypeOf(errors.New("")), reflect.TypeOf(fmt.Errorf("%w", os.ErrExist)), reflect.TypeOf(fmt.Errorf("%w%w", os.ErrExist, os.ErrExist))}

// placeAgain returns what to write so that a variable has the value that is in
// its copy in mod.
func placeAgain(a proto.Again, mod *goloader.CodeModule) (trampoline.Value, error) {
	from, to := mod.Values[a.Name], variable(a.Name)
	if from == 0 {
		return trampoline.Value{}, fmt.Errorf("%s: missing from loaded module", a.Name)
	}
	v := trampoline.Value{Name: a.Name, Addr: to, New: from, Size: uintptr(a.Size), Shrinks: a.Shrinks, Heap: true}
	switch {
	case a.Error:
		was, now := reflect.ValueOf(**(**error)(unsafe.Pointer(&to))), reflect.ValueOf(**(**error)(unsafe.Pointer(&from)))
		if !was.IsValid() || !now.IsValid() || was.Type() != now.Type() || !slices.Contains(errorTypes, was.Type()) {
			return v, fmt.Errorf("initial value changed, and code may compare errors with the old one: %s", a.Name)
		}
		v.Addr, v.New, v.Size = was.Pointer(), now.Pointer(), was.Type().Elem().Size()
	case a.Text:
		v.Shrinks = len(**(**string)(unsafe.Pointer(&from))) < len(**(**string)(unsafe.Pointer(&to)))
	}
	return v, nil
}

// checkInits returns the new variables that inits set, and the names under which
// later patches know the functions that belong to inits, "" for those they
// don't. It returns an error if the program has one of the variables, or has
// changed what they are computed from.
func checkInits(inits []proto.Init) (made []string, names map[string]string, err error) {
	names = map[string]string{}
	types := goloader.HostTypes(shared)
	for _, in := range inits {
		for _, v := range in.Vars {
			if variable(v) == 0 {
				made = append(made, v)
			}
		}
		names[in.Func] = ""
		for name, as := range in.Closures {
			names[name] = as
		}
		for _, v := range in.Vars {
			if variable(v) != 0 && !slices.ContainsFunc(in.Again, func(a proto.Again) bool { return a.Name == v }) {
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

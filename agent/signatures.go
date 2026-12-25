package agent

import (
	"iter"
	"maps"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A function whose signature changed is not redirected: the new one is another
// function, and the name is its from now on. Request.Closures has it as a
// closure without a successor (renumber). internal/diff/replace.go says when that
// is right. The part that only the process can tell is here: that no goroutine
// is left in the old code that calls the old function.
//
// Usually that is so a moment after the redirects are written: until then the
// old function can still start. If the patch sets variables too, that must not
// happen, since the old code may not be made for the new values. Everything is
// written in a stop in which no goroutine is in a caller then.

// patience is how long the callers of a replaced function have to return, and
// the functions in Request.Left.
var patience = 500 * time.Millisecond

// copiesOf returns the entries of all versions of the functions in names, by
// the names the running code has.
func copiesOf(names iter.Seq[string]) map[uintptr]string {
	out := map[uintptr]string{}
	for name := range names {
		if addr, ok := hostSyms[name]; ok && !moved[name] {
			out[addr] = name
		}
		for _, addr := range loadedFuncs[name] {
			out[addr] = name
		}
	}
	return out
}

// left waits until no goroutine is in one of the functions at the entries that
// copies has. If one stays, it returns its name.
func left(copies map[uintptr]string) string {
	return copies[trampoline.WaitLeft(entries(copies), patience)]
}

func entries(copies map[uintptr]string) []uintptr { return slices.Sorted(maps.Keys(copies)) }

// still returns those of the functions that a goroutine is in an old version of,
// and none in the newest. Nothing gets into an old version after a patch, so
// such a goroutine has been in it since before, and nobody has come to call the
// function since, or stayed in it.
func still(names []string) []string {
	copies := copiesOf(slices.Values(names))
	var old, renewed []string
	for _, addr := range trampoline.In(entries(copies)) {
		name := copies[addr]
		switch loaded := loadedFuncs[name]; {
		case len(loaded) == 0: // never patched
		case addr == loaded[len(loaded)-1]:
			renewed = append(renewed, name)
		default:
			old = append(old, name)
		}
	}
	slices.Sort(old)
	return slices.DeleteFunc(slices.Compact(old), func(name string) bool { return slices.Contains(renewed, name) })
}

// frames returns where the PCs are, which are from trampoline.MainStack. The
// functions of the runtime are left out.
func frames(pcs []uintptr) []proto.Frame {
	var out []proto.Frame
	next := true // pc is where the goroutine goes on, not where a call returns to
	for _, pc := range pcs {
		if !next {
			pc--
		}
		f := runtime.FuncForPC(pc)
		if f == nil {
			return nil
		}
		name, entry := f.Name(), f.Entry()
		next = name == "runtime.asyncPreempt" || name == "runtime.sigpanic"
		if strings.HasPrefix(name, "runtime.") {
			continue
		}
		newest := hostSyms[name]
		if loaded := loadedFuncs[name]; len(loaded) > 0 {
			newest = loaded[len(loaded)-1]
		} else if moved[name] {
			newest = 0
		}
		out = append(out, proto.Frame{Func: name, Offset: int(pc - entry), Old: entry != newest})
	}
	return out
}

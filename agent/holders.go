package agent

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/heap"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A variable gets a new computed value only if nothing but the variable has the
// old one: whoever has it would go on with it, which a fresh start does not do.
// hgo looks at what the source tells (internal/diff/steady.go). But a source
// doesn't tell where a pointer ends up. So internal/heap looks at the memory of
// the program, in the same stop of the world in which the new value takes
// effect.

// olds are the old values that are about to go.
type olds struct {
	names   []string // of their variables
	roots   []heap.Root
	holders *heap.Holders
}

// add adds a variable. typ is the symbol of its type.
func (o *olds) add(v *trampoline.Value, typ string, mod *goloader.CodeModule) {
	t := heap.Type(typeNamed(typ, mod))
	if heap.Plain(t) {
		return
	}
	o.names = append(o.names, v.Name)
	o.roots = append(o.roots, heap.Root{Addr: v.Addr, Size: v.Size, Type: t})
	if len(o.roots) == 1 {
		v.Holds = func() bool { return o.holders.Gone() }
	}
}

// typeNamed returns the address of a type's descriptor, 0 if there is none.
func typeNamed(name string, mod *goloader.CodeModule) uintptr {
	if name == "" {
		return 0
	}
	return cmp.Or(goloader.HostType(name), shared[name], mod.Types[name])
}

// prepare gets ready for the search.
func (o *olds) prepare() (err error) {
	if len(o.roots) == 0 {
		return nil
	}
	var named []uintptr
	for _, syms := range []map[string]uintptr{hostSyms, shared} {
		for name, p := range syms {
			if !o.partOf(name) {
				named = append(named, p)
			}
		}
	}
	if o.holders, err = heap.NewHolders(o.roots, goloader.ModulePointers(), append(slices.Clone(copies), trampoline.Setting()), named); err != nil {
		return fmt.Errorf("initial value changed, and there is no telling what has the old one: %s: %w", o.names[0], err)
	}
	o.holders.Own(hostSyms)
	o.holders.Own(shared)
	return nil
}

// partOf reports whether the symbol name can be a part of one of the values. The
// compiler puts parts of initial values in variables that it gives names like
// main..stmp_1. What a value has of those of another package belongs to a
// variable there, and that keeps it.
func (o *olds) partOf(name string) bool {
	pkg, _, ok := strings.Cut(name, "..stmp_")
	return ok && slices.ContainsFunc(o.names, func(v string) bool {
		rest, ok := strings.CutPrefix(v, pkg+".")
		return ok && !strings.Contains(rest, "/")
	})
}

// redirect calls write, which is trampoline.RedirectAllLeft, until nobody has
// one of the values.
func (o *olds) redirect(write func() ([]*trampoline.Patch, error)) ([]*trampoline.Patch, error) {
	if len(o.roots) == 0 {
		return write()
	}
	t0 := time.Now()
	for i := 1; ; i++ {
		// What is in a sync.Pool survives the first one.
		runtime.GC()
		runtime.GC()
		ps, err := write()
		ve := (*trampoline.ValueError)(nil)
		if !errors.As(err, &ve) || ve.Name != o.names[0] || ve.Func != "" {
			return ps, err
		}
		if o.holders.Grow() {
			continue
		}
		if i >= layoutTries || time.Since(t0) > layoutLimit {
			return nil, o.why()
		}
		time.Sleep(time.Duration(i) * 5 * time.Millisecond)
	}
}

// oldError is a reason for a restart.
type oldError struct{ msg string }

func (e *oldError) Error() string { return e.msg }

// why says what the last search found.
func (o *olds) why() error {
	h, name := o.holders, strings.Join(o.names, ", ")
	who := "a value on the heap"
	switch {
	case h.Full:
		return &oldError{"initial value changed, and the old one is too large to find out what still uses it: " + name}
	case h.Unclear, h.Found.Where == heap.Nobody:
		return &oldError{"initial value changed, and there is no telling what still uses the old one: " + name}
	case h.Found.Where == heap.Variable:
		who = variableAt(h.Found.At)
	case h.Found.Where == heap.Goroutine:
		who = "a goroutine"
		if f := h.Found.Func(); f != "" {
			who += " in " + withoutArgs(f)
		}
	case h.Found.Type != 0:
		who = "a value on the heap (" + typeName(uintptr(h.Found.Type)) + ")"
	}
	return &oldError{"initial value changed, and " + who + " still has something of the old one: " + name}
}

// forget clears the copies of the variables in mod. The variables have the
// values now, and the copies would count as somebody who has them.
func forget(again []proto.Again, mod *goloader.CodeModule) {
	for _, a := range again {
		p := mod.Values[a.Name]
		clear(unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), a.Size))
	}
}

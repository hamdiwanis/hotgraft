package agent

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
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
	first   string       // the variable whose Holds looks for holders
	names   []string     // of the variables, without those that only are text or numbers
	copies  [][2]uintptr // where the new values are
	all     []string     // the variables of these
	roots   []heap.Root
	holders *heap.Holders
}

// add adds a variable. typ is the symbol of its type.
func (o *olds) add(v *trampoline.Value, a proto.Again, mod *goloader.CodeModule) {
	if o.first == "" {
		o.first = v.Name
		v.Holds = func() bool { return o.holders.Gone() }
	}
	p := mod.Values[a.Name]
	o.copies, o.all = append(o.copies, [2]uintptr{p, p + uintptr(a.Size)}), append(o.all, a.Name)
	if a.Error {
		return // the object stays
	}
	t := heap.Type(typeNamed(a.Type, mod))
	if heap.Plain(t) {
		return
	}
	o.names = append(o.names, v.Name)
	o.roots = append(o.roots, heap.Root{Addr: v.Addr, Size: v.Size, Type: t})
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
	if o.first == "" {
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
	if o.holders, err = heap.NewHolders(o.roots, image(named), append(slices.Clone(copies), trampoline.Setting()), o.copies); err != nil {
		return fmt.Errorf("initial value changed, and there is no telling what has the old one: %s: %w", o.first, err)
	}
	o.holders.Own(hostSyms)
	o.holders.Own(shared)
	for _, m := range modules {
		o.holders.OwnBlock(unsafe.Pointer(m)) // it has the address of its memory, where a copy can be the first
	}
	return nil
}

// image describes the memory of the program. named are the addresses of its
// variables.
func image(named []uintptr) heap.Image {
	n := hostSyms["runtime.staticuint64s"]
	return heap.Image{Pointers: goloader.ModulePointers(), Variables: goloader.Variables(modules), Named: named, Numbers: [2]uintptr{n, n + 256*8}}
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
	if o.first == "" {
		return write()
	}
	t0 := time.Now()
	for i := 1; ; i++ {
		// What is in a sync.Pool survives the first one.
		runtime.GC()
		runtime.GC()
		ps, err := write()
		ve := (*trampoline.ValueError)(nil)
		if !errors.As(err, &ve) || ve.Name != o.first || ve.Func != "" {
			return ps, err
		}
		if o.holders.Grow() || o.leave() {
			continue
		}
		if i >= layoutTries || time.Since(t0) > layoutLimit {
			return nil, o.why()
		}
		time.Sleep(time.Duration(i) * 5 * time.Millisecond)
	}
}

// leave reports whether the last search found an error variable of the standard
// library, such as html/template.escapeOK, which each template that has run
// points to. The error belongs to the library, and the next search leaves it.
func (o *olds) leave() bool {
	h := o.holders
	if h.Found.Where != heap.Variable || h.Copied {
		return false
	}
	at := h.Found.At - 8 // the error is a pointer to its type and one to its value
	name := variableAt(at)
	if hostSyms[name] != at || !standard(name) {
		return false
	}
	if e := **(**error)(unsafe.Pointer(&at)); !slices.Contains(errorTypes, reflect.TypeOf(e)) || reflect.ValueOf(e).Pointer() != h.Found.To {
		return false
	}
	h.Leave(h.Found.To)
	return true
}

// standard reports whether the symbol name belongs to the standard library,
// false if there is no telling.
func standard(name string) bool {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Path == "" || strings.HasPrefix(name, "main.") || strings.HasPrefix(name, "command-line-arguments.") {
		return false
	}
	return !slices.ContainsFunc(append(info.Deps, &info.Main), func(m *debug.Module) bool {
		rest, ok := strings.CutPrefix(name, m.Path)
		return ok && (rest[0] == '.' || rest[0] == '/')
	})
}

// oldError is a reason for a restart.
type oldError struct{ msg string }

func (e *oldError) Error() string { return e.msg }

// why says what the last search found.
func (o *olds) why() error {
	h, name := o.holders, strings.Join(o.names, ", ")
	if h.Copied {
		i := slices.IndexFunc(o.copies, func(c [2]uintptr) bool { return c[0] <= h.Found.To && h.Found.To < c[1] })
		return &oldError{"initial value changed, and something that was computed with it has a pointer to the variable itself: " + o.all[i]}
	}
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

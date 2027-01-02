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
	names   []string     // of the roots
	uses    []string     // for a root that only has to be as it was: the variables that are computed from it
	copies  [][2]uintptr // where the new values are
	all     []string     // the variables of these
	roots   []heap.Root
	holders *heap.Holders
	excused []uintptr // see excuse
}

// add adds a variable, one of those that inits compute.
func (o *olds) add(v *trampoline.Value, a proto.Again, mod *goloader.CodeModule) {
	if o.first == "" {
		o.first = v.Name
		v.Holds = func() bool { return o.holders.Gone() }
	}
	p := mod.Values[a.Name]
	o.copies, o.all = append(o.copies, [2]uintptr{p, p + uintptr(a.Size)}), append(o.all, a.Name)
	o.root(variable(a.Name), a, "", mod)
}

// use adds a variable that must be as it was, since those in by are computed
// from it.
func (o *olds) use(a proto.Again, by string, mod *goloader.CodeModule) {
	if addr := variable(a.Name); addr != 0 && !slices.Contains(o.names, a.Name) {
		o.root(addr, a, by, mod)
	}
}

func (o *olds) root(addr uintptr, a proto.Again, by string, mod *goloader.CodeModule) {
	o.names, o.uses = append(o.names, a.Name), append(o.uses, by)
	o.roots = append(o.roots, heap.Root{Addr: addr, Size: uintptr(a.Size), Type: heap.Type(typeNamed(a.Type, mod)), Stays: by != "" || a.Error})
}

// unchanged returns an error if what in computes would not be what a fresh start
// makes of it, because the program has changed what it uses.
func unchanged(in proto.Init) error {
	if len(in.Uses) == 0 && !in.Dir && !in.Env && !in.Local {
		return nil
	}
	what, vars := "new global set by init", strings.Join(in.Vars, ", ")
	if len(in.Again) > 0 {
		what = "initial value changed"
	}
	b := began.Load()
	if b == nil {
		return fmt.Errorf("%s, and there is no telling whether what it uses is as it was: %s", what, vars)
	}
	if why := b.elsewhere(in); why != "" {
		return fmt.Errorf("%s, and %s: %s", what, why, vars)
	}
	o := &olds{}
	for _, a := range in.Uses {
		o.use(a, vars, nil)
	}
	if len(o.roots) == 0 {
		return nil
	}
	o.first = vars
	if err := o.prepare(); err != nil {
		return err
	}
	t0 := time.Now()
	for {
		gone := false
		trampoline.Stopped(func() { gone = o.holders.Gone() })
		switch {
		case gone:
			return nil
		case o.holders.Changed:
			return o.changed()
		case o.holders.Busy && time.Since(t0) < layoutLimit: // the garbage collector runs
			time.Sleep(time.Millisecond)
		case !o.holders.Grow():
			return fmt.Errorf("%s, and there is no telling whether what it uses is as it was: %s", what, vars)
		}
	}
}

// changed says which variable the last search found to be another one than when
// main began.
func (o *olds) changed() error {
	name := o.names[o.holders.Root]
	if by := o.uses[o.holders.Root]; by != "" {
		return &oldError{"new global set by init, and it uses " + name + ", which no longer has its initial value: " + by}
	}
	return &oldError{"initial value changed, and the program may have changed it since: " + name}
}

// typeNamed returns the address of a type's descriptor, 0 if there is none. mod,
// which can be nil, is a module that is not in use yet.
func typeNamed(name string, mod *goloader.CodeModule) uintptr {
	if name == "" {
		return 0
	}
	own := uintptr(0)
	if mod != nil {
		own = mod.Types[name]
	}
	return cmp.Or(goloader.HostType(name), shared[name], own)
}

// prepare gets ready for the search.
func (o *olds) prepare() (err error) {
	if o.first == "" {
		return nil
	}
	named := o.named(hostSyms, shared)
	b := began.Load()
	if b == nil {
		return fmt.Errorf("initial value changed, and there is no telling whether the program has changed it: %s", o.first)
	}
	in := image(named)
	in.Start = b.memory
	if o.holders, err = heap.NewHolders(o.roots, in, append(slices.Clone(copies), trampoline.Setting()), o.copies); err != nil {
		return fmt.Errorf("initial value changed, and there is no telling what has the old one: %s: %w", o.first, err)
	}
	o.holders.Own(hostSyms)
	o.holders.Own(shared)
	return nil
}

// named returns the addresses of the variables in syms, without those of parts of
// the values.
func (o *olds) named(syms ...map[string]uintptr) (named []uintptr) {
	parts := map[uintptr]bool{}
	for _, syms := range syms {
		for name, p := range syms {
			if o.partOf(name) {
				parts[p] = true
			} else if !marker(name) {
				named = append(named, p)
			}
		}
	}
	// A variable without a size can have the same address.
	return slices.DeleteFunc(named, func(p uintptr) bool { return parts[p] })
}

// marker reports whether a symbol is not a variable, but where the linker says
// that the variables of one kind begin or end. The first one there can be a part
// of a value. That has no symbol then, unless the program is linked with cgo on
// Linux or macOS.
func marker(name string) bool {
	switch name {
	case "runtime.data", "runtime.edata", "runtime.bss", "runtime.ebss", "runtime.noptrdata", "runtime.enoptrdata",
		"runtime.noptrbss", "runtime.enoptrbss", "runtime.covctrs", "runtime.ecovctrs", "runtime.end":
		return true
	}
	return false
}

// image describes the memory of the program. named are the addresses of its
// variables.
func image(named []uintptr) heap.Image {
	n := hostSyms["runtime.staticuint64s"]
	lazy := []heap.Type{heap.TypeOf(reflect.TypeFor[*strings.Replacer]())}
	if t := typeNamed("type:*html/template.Template", nil); t != 0 {
		lazy = append(lazy, heap.Type(t))
	}
	return heap.Image{
		Pointers: goloader.ModulePointers(), Variables: goloader.Variables(modules), Named: named, Numbers: [2]uintptr{n, n + 256*8},
		Lazy: lazy, Flat: []heap.Type{heap.TypeOf(reflect.TypeFor[time.Time]())},
	}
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
		if o.holders.Grow() || o.leave() || o.excuse() {
			continue
		}
		if o.holders.Changed {
			return nil, o.changed()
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

// excuse reports whether the last search found something that the next one
// excuses: a variable of the standard library, such as time.UTC, that a program
// doesn't set to what it had anyway, or the contents of a literal (main..stmp_0),
// which are mostly there for code to copy.
func (o *olds) excuse() bool {
	h := o.holders
	p := h.Found.At
	if h.Found.Where != heap.Variable || h.Copied || slices.Contains(o.excused, p) {
		return false
	}
	if name := variableAt(p); !strings.Contains(name, "..stmp_") && !standard(name) {
		return false
	}
	o.excused = append(o.excused, p)
	h.Excuse(p)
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
	h, name := o.holders, strings.Join(o.all, ", ")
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

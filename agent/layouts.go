package agent

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/heap"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// This file is for hgo's -struct-fields, which is on by default. A struct type
// whose fields changed gets its new layout where its descriptor is
// (internal/goloader/link/layout.go), in the same stop of the world as the
// redirects. That is right as long as nothing with the old layout is left, and
// the program restarts otherwise:
//
//   - a value on the heap (internal/heap);
//   - one on a stack: hgo knows which functions can have one, and no goroutine
//     may be in those (proto.Request.Left);
//   - one in a package-level variable: hgo knows that from the source;
//   - a closure that keeps its old code, which internal/heap finds too;
//   - what some package has found out about the type with reflect and keeps.
//
// Values that nothing uses any more don't count, so the garbage collector has to
// run first.

// layoutErr is why the program can't be patched like that.
var layoutErr = errors.New("and the program was started without -struct-fields")

// forLayouts notes the types of the values from now on, if hgo asks for it.
func forLayouts() {
	on := os.Getenv(proto.LayoutEnv)
	_ = os.Unsetenv(proto.LayoutEnv)
	if on != "" && os.Getenv("HOTGRAFT") != "off" {
		if layoutErr = heap.Start(); layoutErr != nil {
			layoutErr = fmt.Errorf("and -struct-fields does not work here: %w", layoutErr)
		}
	}
}

// layout is a descriptor to change.
type layout struct {
	name string // the symbol
	typ  heap.Type
	new  []heap.Type // the new contents; not all are types, but some are
}

// layouts is what a patch does to types.
type layouts struct {
	name   string // proto.Layouts.Name
	list   []layout
	relaid bool
	called bool // functions of the program that may have dropped its values
	search *heap.Search
	// closures are those that keep their old code, by its address.
	closures map[uintptr]string
	stale    []string  // descriptors of earlier patches that new code must not use
	hide     []uintptr // the same for shapes, of the program too
}

// prepareLayouts finds the descriptors that req is about.
func prepareLayouts(req *proto.Layouts, closures map[uintptr]string) (*layouts, error) {
	if req == nil {
		return &layouts{}, nil
	}
	ls := &layouts{name: req.Name, closures: closures, relaid: len(req.Relaid)+len(req.Generics) > 0}
	if layoutErr != nil {
		return nil, ls.fail(layoutErr.Error())
	}
	if ls.relaid && len(req.Early) > 0 {
		before, ok := goloader.InitedBefore(hostSyms, reflect.TypeFor[layouts]().PkgPath())
		for _, pkg := range req.Early {
			if !ok || slices.Contains(before, pkg) {
				return nil, ls.fail("and the init of " + strings.ReplaceAll(pkg, "%2e", ".") + " may have made values before hotgraft was there")
			}
		}
	}
	known := map[heap.Type]bool{} // that are right, or will be
	find := func(names []string, f func(name string, t heap.Type)) {
		for _, name := range names {
			for _, p := range []uintptr{goloader.HostType(name), shared[name]} {
				if t := heap.Type(p); t != 0 && !known[t] {
					known[t] = true
					f(name, t)
				}
			}
		}
	}
	find(req.Relaid, func(name string, t heap.Type) {
		ls.list = append(ls.list, layout{name: name, typ: t})
	})
	find(req.Tags, func(name string, t heap.Type) { ls.list = append(ls.list, layout{name: name, typ: t}) })
	find(req.Fit, func(string, heap.Type) {})

	var own, made []heap.Type
	for _, t := range append(goloader.OwnTypes(), reflect.TypeFor[trampoline.Value]()) {
		own = append(own, heap.TypeOf(t))
	}
	// A pointer, slice or channel type that reflect made says nothing about
	// the fields, and has to stay what it is.
	for _, name := range []string{"ptrType", "sliceType", "chanType", "cacheKey"} {
		if t := goloader.HostType("type:reflect." + name); t != 0 {
			own = append(own, heap.Type(t))
		}
	}
	// The addresses of the first and the last of all types.
	if t := goloader.HostType("type:github.com/goccy/go-json/internal/runtime.TypeAddr"); t != 0 {
		own = append(own, heap.Type(t))
	}
	for _, name := range []string{"type:*reflect.ptrType", "type:reflect.cacheKey"} { // in reflect.ptrMap and lookupCache
		if t := goloader.HostType(name); t != 0 {
			made = append(made, heap.Type(t))
		}
	}
	var changed []heap.Type
	for _, l := range ls.list {
		changed = append(changed, l.typ)
	}
	if ls.relaid {
		find(req.Shapes, func(_ string, t heap.Type) { changed = append(changed, t) })
	}
	var err error
	each := func(f func(name string, t heap.Type)) {
		goloader.EachHostType(func(p uintptr) { f("", heap.Type(p)) })
		for name, p := range shared {
			if strings.HasPrefix(name, "type:") {
				f(name, heap.Type(p))
			}
		}
	}
	// drop is for a type that only code refers to. New code gets its own.
	drop := func(name string, t heap.Type) {
		known[t] = true
		ls.hide = append(ls.hide, uintptr(t))
		if name != "" {
			ls.stale = append(ls.stale, name)
		}
	}
	shape := func(t heap.Type) bool { return strings.Contains(goloader.TypeName(uintptr(t)), "go.shape.") }
	if len(req.Generics) > 0 {
		each(func(name string, t heap.Type) {
			switch {
			case known[t] || !slices.Contains(req.Generics, goloader.GenericOf(uintptr(t))):
			case shape(t):
				drop(name, t)
				changed = append(changed, t)
			case err == nil:
				// Code can come back to it, and values of it have the old layout.
				err = ls.fail("and the new code no longer has " + typeName(uintptr(t)))
			}
		})
	}
	ls.search = heap.NewSearch(changed, nil, ls.relaid, goloader.ModuleData(), own, made)
	if ls.relaid {
		ls.search.Closures = entries(closures)
	}
	each(func(name string, t heap.Type) {
		if !ls.search.Concerns(t) {
			return
		}
		ls.search.Add(t)
		k := reflect.Kind(0)
		if ls.relaid && !known[t] {
			k = ls.search.Kind(t)
		}
		if k != reflect.Struct && k != reflect.Array && k != reflect.Map {
			return
		}
		if strings.HasPrefix(name, "type:noalg.") {
			// Only code refers to one of those, and all that did is replaced.
			ls.stale = append(ls.stale, name)
		} else if shape(t) {
			drop(name, t)
		} else if err == nil {
			err = ls.fail("and the new code no longer has " + typeName(uintptr(t)))
		}
	})
	if err == nil {
		err = ls.addMade()
	}
	return ls, err
}

// usedEarly returns what the init of the packages pkgs and the functions of
// inits use that could have to do with the changed types, "" if nothing. They
// are new code and run while the types still have the old fields and tags.
func (ls *layouts) usedEarly(linker *goloader.Linker, pkgs []string, inits []proto.Init, affected []string) string {
	changed := map[string]bool{}
	for _, l := range ls.list {
		changed[l.name] = true
	}
	return usedEarly(linker, pkgs, inits, affected, changed, func(t reflect.Type) bool { return ls.search.Concerns(heap.TypeOf(t)) })
}

// usedEarly returns what the init of the packages pkgs and the functions of
// inits use that could have to do with the types changed, by symbol, "" if
// nothing. is reports whether a type is one of them, or has one in it. Code that
// makes a value, or takes one out of an interface, refers to the type. If not,
// it gets one from the program's own functions and variables: affected are the
// packages that can have those.
func usedEarly(linker *goloader.Linker, pkgs []string, inits []proto.Init, affected []string, changed map[string]bool, is func(reflect.Type) bool) string {
	own := fresh{pkgs: map[string]string{}}
	for _, p := range affected {
		own.pkgs[goloader.PathToPrefix(p)] = p
	}
	var funcs []string
	for _, in := range inits {
		funcs = append(funcs, in.Func)
	}
	seen := map[reflect.Type]bool{}
	all, host := goloader.InitUses(linker, pkgs, funcs)
	slices.Sort(all)
	for _, name := range all {
		typ := name
		if itab, ok := strings.CutPrefix(name, "go:itab."); ok {
			typ, _, _ = strings.Cut(itab, ",")
			typ = "type:" + typ
		}
		if code := strings.HasPrefix(typ, "type:."); code || !strings.HasPrefix(typ, "type:") {
			// The init of a package comes after those of its imports, and
			// type:.eq.T compares two values.
			// What the dictionary of a generic function refers to is not known
			// here, but its name has the type arguments.
			dict := strings.Contains(name, "..dict.")
			if host[name] && !strings.HasSuffix(name, "..inittask") && (own.owner(name) != "" || (code || dict) && own.in(name)) {
				return strings.NewReplacer("%2e", ".", "..dict.", ".").Replace(name)
			}
			continue
		}
		p := shared[typ]
		if p == 0 {
			p = goloader.HostType(typ)
		}
		if changed[typ] || host[name] && leadsTo(typeAt(p), own, is, seen) {
			return strings.ReplaceAll(strings.TrimPrefix(typ, "type:"), "%2e", ".")
		}
	}
	return ""
}

// leadsTo reports whether code that has the type t can get to one for which is
// is true with reflect, or might. It adds to seen the types that don't.
func leadsTo(t reflect.Type, own fresh, is func(reflect.Type) bool, seen map[reflect.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	if is(t) {
		return true
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
		return leadsTo(t.Elem(), own, is, seen)
	case reflect.Map:
		return leadsTo(t.Key(), own, is, seen) || leadsTo(t.Elem(), own, is, seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if leadsTo(t.Field(i).Type, own, is, seen) {
				return true
			}
		}
	case reflect.Func:
		for i := range t.NumIn() {
			if leadsTo(t.In(i), own, is, seen) {
				return true
			}
		}
		for i := range t.NumOut() {
			if leadsTo(t.Out(i), own, is, seen) {
				return true
			}
		}
	case reflect.Interface:
		// Its methods can have one as a parameter or result. To ask reflect for
		// them would make the linker keep the methods of all types.
		return t.NumMethod() > 0 && t != reflect.TypeFor[error]() &&
			(t.PkgPath() == "" || strings.Contains(t.Name(), "[") || slices.ContainsFunc(slices.Collect(maps.Values(own.pkgs)), func(p string) bool { return p == t.PkgPath() }))
	}
	return false
}

// addMade adds the types that reflect made of the changed ones.
func (ls *layouts) addMade() (err error) {
	for _, name := range []string{"reflect.ptrMap", "reflect.lookupCache"} {
		m := syncMap(name)
		if m == nil {
			continue
		}
		m.Range(func(_, v any) bool {
			t := (*[2]heap.Type)(unsafe.Pointer(&v))[1]
			if !ls.search.Concerns(t) {
				return true
			}
			switch ls.search.Kind(t) {
			case reflect.Struct, reflect.Array, reflect.Map:
				if ls.relaid {
					err = ls.fail("and reflect made " + typeName(uintptr(t)))
				}
			}
			ls.search.Add(t)
			return true
		})
	}
	return err
}

// syncMap returns a package-level variable of the program, nil if it has none
// of that name.
func syncMap(name string) *sync.Map {
	p := variable(name)
	return (*sync.Map)(*(*unsafe.Pointer)(unsafe.Pointer(&p)))
}

// load returns what to load for the new layouts.
func (ls *layouts) load() []string {
	var out []string
	for _, l := range ls.list {
		out = append(out, goloader.LayoutOf(l.name))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// layoutValue is the name of the trampoline.Values for descriptors.
const layoutValue = "layout"

// place returns what to write, from mod.
func (ls *layouts) place(mod *goloader.CodeModule) ([]trampoline.Value, error) {
	var vs []trampoline.Value
	for i := range ls.list {
		l := &ls.list[i]
		p := mod.Layout(l.name)
		if p == 0 {
			return nil, fmt.Errorf("%s: missing from loaded module", l.name)
		}
		data, ok := goloader.NewLayout(uintptr(l.typ), p)
		if !ok {
			return nil, ls.fail("and not only its fields")
		}
		l.new = make([]heap.Type, len(data))
		for i, w := range data {
			l.new[i] = heap.Type(w)
		}
		clear(data)
		v := trampoline.Value{Name: layoutValue, Addr: uintptr(l.typ), New: uintptr(unsafe.Pointer(&l.new[0])), Size: uintptr(len(data)) * 8, Type: true}
		if i == 0 {
			v.Holds = ls.search.Gone
		}
		vs = append(vs, v)
	}
	return vs, nil
}

// How often to look again for values that were in use, and for how long.
const (
	layoutTries = 8
	layoutLimit = 2 * time.Second
)

// redirect calls write, which is trampoline.RedirectAllLeft, until nothing with
// an old layout is left.
func (ls *layouts) redirect(write func() ([]*trampoline.Patch, error)) ([]*trampoline.Patch, error) {
	if len(ls.list) == 0 {
		if ls.relaid && len(ls.closures) > 0 { // no search without a descriptor to write
			return nil, ls.fail("and closures may keep their old code: " + withoutArgs(slices.Min(slices.Collect(maps.Values(ls.closures)))))
		}
		return write()
	}
	var at []uintptr
	for _, l := range ls.list {
		at = append(at, uintptr(l.typ))
	}
	restore, err := goloader.UnprotectTypes(at)
	clear(at) // or the search finds it
	if err != nil {
		return nil, ls.fail("and " + err.Error())
	}
	defer func() { _ = restore() }()
	t0 := time.Now()
	for i := 1; ; i++ {
		if err := ls.forget(); err != nil {
			return nil, err
		}
		ls.search.Skip = append(goloader.TypeLists(hostSyms), ls.registered()...)
		if err := ls.addMade(); err != nil {
			return nil, err
		}
		// What is in a sync.Pool survives the first one.
		runtime.GC()
		runtime.GC()
		ps, err := write()
		ve := (*trampoline.ValueError)(nil)
		if !errors.As(err, &ve) || ve.Name != layoutValue {
			return ps, err
		}
		if i >= layoutTries || time.Since(t0) > layoutLimit {
			return nil, ls.why()
		}
		time.Sleep(time.Duration(i) * 5 * time.Millisecond)
	}
}

// layoutError is a reason for a restart.
type layoutError struct{ msg string }

func (e *layoutError) Error() string { return e.msg }

// why says what the last search found.
func (ls *layouts) why() error {
	s := ls.search
	switch {
	case !s.Busy && s.Count == 0 && s.Closure != 0:
		return ls.fail("and a closure that is in use keeps its old code: " + withoutArgs(ls.closures[s.Closure]))
	case s.Busy, s.Count == 0:
		return ls.fail("which was in use all the time")
	case s.About:
		in := variableAt(s.At)
		if s.In != 0 {
			in = "a value of type " + typeName(uintptr(s.In))
		}
		return ls.fail("and a package may have noted its fields in " + in)
	}
	of := "it"
	if name := typeName(uintptr(s.Type)); strings.HasPrefix(name, "struct { F uintptr") {
		of = "a closure that has one" // as the compiler lays it out
	} else if name = strings.Replace(name, "map.group[", "map[", 1); name != ls.name {
		of = name
	}
	if s.In != 0 {
		of = "a channel for " + of
	} else {
		of = "a value of " + of
	}
	if s.Count == 1 {
		return ls.fail("and " + of + " is in use")
	}
	return ls.fail(fmt.Sprintf("and %d values are in use, one is %s", s.Count, of))
}

// withoutArgs shortens the type arguments in the name of a function, which have
// all the fields.
func withoutArgs(name string) string {
	from, to := strings.Index(name, "["), strings.LastIndex(name, "]")
	if from < 0 || to < from {
		return name
	}
	return name[:from] + "[...]" + name[to+1:]
}

// typeName names a type for a message.
func typeName(t uintptr) string {
	name := goloader.TypeName(t)
	if strings.Contains(name, "[go.shape.") {
		name = withoutArgs(name)
	}
	return name
}

func (ls *layouts) fail(why string) error {
	return &layoutError{"type changed: " + ls.name + ", " + why}
}

// drop returns symbols without the descriptors that are out of date.
func (ls *layouts) drop(symbols map[string]uintptr) {
	maps.DeleteFunc(symbols, func(name string, _ uintptr) bool { return slices.Contains(ls.stale, name) })
}

// variableAt names the package-level variable at addr, as well as the symbols
// tell.
func variableAt(addr uintptr) string {
	name, at := "a variable", uintptr(0)
	for _, syms := range []map[string]uintptr{hostSyms, shared} {
		for n, p := range syms {
			// A symbol of the linker, runtime.bss for example, is where a variable is.
			if p <= addr && addr-p < 1<<16 && (p > at || p == at && strings.HasPrefix(name, "runtime.")) {
				name, at = strings.ReplaceAll(n, "%2e", "."), p
			}
		}
	}
	return name
}

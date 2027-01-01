package agent

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A type descriptor of the program keeps the methods that it was linked with,
// so a template that asks for a new one would not find it. What it asks is
// reflect.Value.MethodByName, and that is a function like any other: with the
// first such method it gets a jump to methodByName, which knows what came and
// what is gone. hgo only sends a method if nothing else in the program can find
// out about it (cmd/hgo/methods.go).

// lookups has, by type, the methods that are not as the descriptor of the type
// says: nil for one that is gone. A table is never changed once it is in use:
// any goroutine may be reading it.
type lookups map[typeKey]map[string]*method

// typeKey stands for a type. It is not the address, since the search for values
// of a type whose fields change would find that (layouts.go).
type typeKey uintptr

func keyOf(typ uintptr) typeKey { return typeKey(^typ) }

// method is the newest version of a method.
type method struct {
	typ reflect.Type // without the receiver
	// code calls what interfaces call, which gets the receiver as a pointer,
	// whatever it is. Its type is made with that, and not with the real one: a
	// patch can bring the real one, and there must not be two of it.
	code reflect.Value
}

var (
	// newest is what methodByName goes by.
	newest atomic.Pointer[lookups]
	// tables are all that newest had. It is written while the world is stopped,
	// without a write barrier, so something else has to refer to them.
	tables []*lookups
	// hooked is whether reflect.Value.MethodByName has the jump.
	hooked bool

	// typeMethod is (*reflect.rtype).MethodByName, and valueMethod reflect's
	// Value.Method. Code that calls them makes the linker keep every exported
	// method of every type, so this only refers to them.
	typeMethod  func(typ unsafe.Pointer, name string) (reflect.Method, bool)
	valueMethod = reflect.Value.Method
	// byName makes sure that the program has the function.
	byName = reflect.Value.MethodByName
)

// methodByName takes the place of reflect.Value.MethodByName.
func methodByName(v reflect.Value, name string) reflect.Value {
	if !v.IsValid() {
		panic(&reflect.ValueError{Method: "reflect.Value.MethodByName", Kind: reflect.Invalid})
	}
	typ := v.Type()
	p := pointerIn(&typ)
	if m, ok := (*newest.Load())[keyOf(uintptr(p))][name]; ok {
		if m == nil {
			return reflect.Value{}
		}
		return m.of(v)
	}
	if m, ok := typeMethod(p, name); ok {
		return valueMethod(v, m.Index)
	}
	return reflect.Value{} // also for v.Method(i), whose type is that of a function
}

// pointerIn returns the second word of an interface value.
func pointerIn[T any](i *T) unsafe.Pointer { return (*[2]unsafe.Pointer)(unsafe.Pointer(i))[1] }

// of returns the method of v as a function, which is what Value.Method does.
func (m *method) of(v reflect.Value) reflect.Value {
	f := reflect.MakeFunc(m.typ, func(in []reflect.Value) []reflect.Value {
		recv := v.Interface() // now: the method gets v as it is when it is called
		in = append([]reflect.Value{reflect.ValueOf(pointerIn(&recv))}, in...)
		if m.typ.IsVariadic() {
			return m.code.CallSlice(in)
		}
		return m.code.Call(in)
	})
	if !v.CanInterface() {
		// It is from an unexported field. Then the method can't be called
		// either, and that shows when someone tries.
		f = reflect.ValueOf(struct{ f any }{f.Interface()}).Field(0).Elem()
	}
	return f
}

// newMethod returns the method with that type and code.
func newMethod(typ reflect.Type, code uintptr) (m *method, err error) {
	defer func() { // reflect has a limit for the number of parameters
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	in, out := []reflect.Type{reflect.TypeFor[unsafe.Pointer]()}, []reflect.Type{}
	for i := range typ.NumIn() {
		in = append(in, typ.In(i))
	}
	for i := range typ.NumOut() {
		out = append(out, typ.Out(i))
	}
	return &method{typ, funcAt(reflect.FuncOf(in, out, typ.IsVariadic()), code)}, nil
}

// funcAt returns the function at entry, which has the type typ.
func funcAt(typ reflect.Type, entry uintptr) reflect.Value {
	f := &entry
	return reflect.NewAt(typ, unsafe.Pointer(&f)).Elem()
}

// lookupsOf returns what to load for the methods that change.
func lookupsOf(changes map[string]proto.Lookups) (load []string) {
	for _, typ := range slices.Sorted(maps.Keys(changes)) {
		for _, name := range changes[typ].New {
			load = append(load, goloader.MethodOf("type:"+typ, name))
		}
	}
	return load
}

// hook sends reflect.Value.MethodByName to methodByName. With nothing in newest
// yet, that does the same.
func hook() error {
	if hooked {
		return nil
	}
	from, entry := hostSyms["reflect.Value.MethodByName"], hostSyms["reflect.(*rtype).MethodByName"]
	if from == 0 || entry == 0 || from != reflect.ValueOf(byName).Pointer() {
		return errors.New("the program has no reflect.Value.MethodByName")
	}
	typeMethod = funcAt(reflect.TypeOf(typeMethod), entry).Interface().(func(unsafe.Pointer, string) (reflect.Method, bool))
	newest.Store(&lookups{})
	if _, err := trampoline.RedirectAll([]trampoline.Jump{{From: from, To: reflect.ValueOf(methodByName).Pointer()}}); err != nil {
		return err
	}
	hooked = true
	return nil
}

// nextLookups returns newest as it is with the changes. mod has what lookupsOf
// said, if that was anything.
func nextLookups(changes map[string]proto.Lookups, mod *goloader.CodeModule) (*lookups, error) {
	next := maps.Clone(*newest.Load())
	for typ, c := range changes {
		// As for Request.Find: the types are not among the symbols.
		p := cmp.Or(goloader.HostType("type:"+typ), shared["type:"+typ])
		if p == 0 {
			return nil, fmt.Errorf("the program does not have the type %s", typ)
		}
		methods := map[string]*method{}
		for _, name := range c.Gone {
			methods[name] = nil
		}
		for _, name := range c.New {
			t, code, ok := mod.Method("type:"+typ, name)
			if !ok {
				return nil, fmt.Errorf("%s.%s: missing from loaded module", typ, name)
			}
			m, err := newMethod(t, code)
			if err != nil {
				return nil, err
			}
			methods[name] = m
		}
		next[keyOf(p)] = methods
	}
	tables = append(tables, &next)
	return &next, nil
}

// lookedUpEarly returns what the init of the packages pkgs and the functions of
// inits use that could have to do with a type whose methods change, and one of
// those types. It is "" if nothing does.
func lookedUpEarly(linker *goloader.Linker, pkgs []string, inits []proto.Init, affected []string, changes map[string]proto.Lookups) (typ, uses string) {
	changed, at := map[string]bool{}, map[reflect.Type]bool{}
	for _, typ := range slices.Sorted(maps.Keys(changes)) {
		for _, name := range []string{"type:" + typ, "type:*" + typ} {
			changed[name] = true
			if p := cmp.Or(goloader.HostType(name), shared[name]); p != 0 {
				at[typeAt(p)] = true
			}
		}
	}
	first := slices.Min(slices.Collect(maps.Keys(changes)))
	return strings.ReplaceAll(strings.TrimPrefix(first, "*"), "%2e", "."), usedEarly(linker, pkgs, inits, affected, changed, func(t reflect.Type) bool { return at[t] })
}

// lookupsValue is the trampoline.Value that puts *next into newest. It stands
// for a type descriptor: no code has read half of it.
func lookupsValue(next **lookups) trampoline.Value {
	return trampoline.Value{Name: "methods", Addr: uintptr(unsafe.Pointer(&newest)), New: uintptr(unsafe.Pointer(next)), Size: unsafe.Sizeof(*next), Type: true}
}

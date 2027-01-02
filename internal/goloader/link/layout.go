package link

import (
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

// This file is a hotgraft addition. An edit can change the fields of a struct
// type. The program's descriptor of the type then gets the new contents where
// it is: every other type that refers to it, each interface value and all code
// go on with the same address, which is what makes it the same type.
//
// The descriptor in the object is loaded as data under another name (LayoutOf),
// since the type itself is the program's. Only what depends on the fields is
// taken from it. The name, the methods and the pointer type stay.

const layoutPrefix = "layout·"

// LayoutOf returns the name under which ReadObjFuncs adds the new descriptor of
// the type with this symbol name.
func LayoutOf(name string) string { return ValueOf(layoutPrefix + name) }

// Layout returns where the module has LayoutOf(name), 0 if it doesn't.
func (cm *CodeModule) Layout(name string) uintptr { return cm.Values[layoutPrefix+name] }

// OwnTypes returns the types of what the loader has with addresses of type
// descriptors in it.
func OwnTypes() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[_type](), reflect.TypeFor[itab](), reflect.TypeFor[moduledata](), reflect.TypeFor[CodeModule](),
		reflect.TypeFor[map[string]uintptr](), reflect.TypeFor[map[uintptr]typeOff](),
	}
}

// addLayout makes the symbol LayoutOf(name): the descriptor without methods,
// and without what offsets in it refer to, which are not for a module's data.
func (linker *Linker) addLayout(name string) {
	s, ok := linker.ObjSymbolMap[name]
	if !ok {
		return
	}
	c := *s
	c.Name, c.Reloc = LayoutOf(name), nil
	for _, r := range s.Reloc {
		if r.Size != constants.PtrSize {
			continue
		}
		if r.SymName == name { // where the fields are
			r.SymName = c.Name
		}
		c.Reloc = append(c.Reloc, r)
	}
	linker.ObjSymbolMap[c.Name] = &c
}

// fixedSize is the size of the part of a descriptor that depends on its kind,
// before the uncommonType and the fields; 0 for those that have no layout.
func (t *_type) fixedSize() uintptr {
	const ptr = constants.PtrSize
	switch t.Kind() {
	case reflect.Struct:
		return unsafe.Sizeof(structType{})
	case reflect.Array:
		return unsafe.Sizeof(_type{}) + 3*ptr
	case reflect.Map:
		if t.tflag&tflagUncommon != 0 {
			return uintptr(unsafe.Pointer(t.uncommon())) - uintptr(unsafe.Pointer(t))
		}
		return mapTypeSize
	}
	return 0
}

// NewLayout returns the contents for the descriptor at old, one of the program
// or of an earlier patch, after it got the layout in the one at new, which was
// loaded as LayoutOf. ok is false if they are not alike enough.
func NewLayout(old, new uintptr) (data []uintptr, ok bool) {
	t, n := (*_type)(adduintptr(old, 0)), (*_type)(adduintptr(new, 0))
	size := t.fixedSize()
	if size == 0 || t.Kind() != n.Kind() || t.hash != n.hash || (t.tflag^n.tflag)&(tflagNamed|tflagUncommon) != 0 {
		return nil, false
	}
	data = make([]uintptr, size/constants.PtrSize)
	copy(data, unsafe.Slice((*uintptr)(unsafe.Pointer(n)), len(data)))
	d := (*_type)(unsafe.Pointer(&data[0]))
	d.str, d.ptrToThis = t.str, t.ptrToThis
	d.tflag = d.tflag&^tflagExtraStar | t.tflag&tflagExtraStar
	return data, true
}

// UnprotectTypes makes the program's descriptors at the addresses writable.
// restore undoes that. Those of patches are in memory that stays writable.
func UnprotectTypes(at []uintptr) (restore func() error, err error) {
	md := firstmoduledata
	lo, hi := ^uintptr(0), uintptr(0)
	for _, p := range at {
		if p >= md.types && p < md.etypes {
			lo, hi = min(lo, p), max(hi, p+(*_type)(adduintptr(p, 0)).fixedSize())
		}
	}
	if hi == 0 {
		return func() error { return nil }, nil
	}
	return mmap.Unprotect(lo, hi-lo)
}

// EachHostType calls f with the address of each type that the program itself
// has.
func EachHostType(f func(typ uintptr)) {
	host := map[*_type]bool{}
	for _, types := range hostTypes.byHash {
		for _, t := range types {
			f(uintptr(unsafe.Pointer(t)))
			host[t] = true
		}
	}
	for t := range hostTypes.hidden { // those of patches
		if !host[t] {
			f(uintptr(unsafe.Pointer(t)))
		}
	}
}

// TypeName returns what reflect calls the type at typ.
func TypeName(typ uintptr) string { return (*_type)(adduintptr(typ, 0)).String() }

// GenericOf returns the symbol name, without the "type:", of the generic type
// that the type at typ is an instance of, "" if it is none.
func GenericOf(typ uintptr) string {
	if (*_type)(adduintptr(typ, 0)).tflag&tflagNamed == 0 {
		return ""
	}
	var v any
	(*[2]uintptr)(unsafe.Pointer(&v))[0] = typ
	t := reflect.TypeOf(v)
	name, _, ok := strings.Cut(t.Name(), "[")
	if !ok {
		return ""
	}
	return obj.PathToPrefix(t.PkgPath()) + "." + name
}

// HostModule tells where the runtime.moduledata of the program is, before its
// symbols are known.
func HostModule(md unsafe.Pointer) { firstmoduledata = (*moduledata)(md) }

// AfterInit makes the program call f when all packages are initialized, right
// before main. It is for a package that is being initialized now. If there is
// nothing else to initialize, it returns false.
func AfterInit(f func()) bool {
	tasks := firstmoduledata.inittasks
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		if t.state != 0 || t.nfns == 0 {
			continue
		}
		// The runtime reads the address of each function when it calls it.
		last := (*uintptr)(unsafe.Add(unsafe.Pointer(t), unsafe.Sizeof(*t)+uintptr(t.nfns-1)*unsafe.Sizeof(uintptr(0))))
		lastInit, afterInit = *last, f
		call := callLastInit
		*last = **(**uintptr)(unsafe.Pointer(&call))
		return true
	}
	return false
}

var (
	lastInit  uintptr
	afterInit func()
)

func callLastInit() {
	p := &lastInit // a function value points to where the code's address is
	(*(*func())(unsafe.Pointer(&p)))()
	afterInit()
}

func initedBefore(md *moduledata, tasks map[uintptr]string, pkg string) (before []string, ok bool) {
	for _, t := range md.inittasks {
		name := tasks[uintptr(unsafe.Pointer(t))]
		if name == pkg {
			return before, true
		}
		before = append(before, name)
	}
	return nil, false
}

// InitedBefore returns the symbol prefixes of the program's packages that were
// initialized before pkg. ok is false if that can't be told.
func InitedBefore(symPtr map[string]uintptr, pkg string) (before []string, ok bool) {
	tasks := map[uintptr]string{}
	for name, addr := range symPtr {
		if p, is := strings.CutSuffix(name, "..inittask"); is {
			tasks[addr] = p
		}
	}
	return initedBefore(firstmoduledata, tasks, obj.PathToPrefix(pkg))
}

// ModuleData returns the parts of memory with the package-level variables that
// can have pointers: those of the program and of all patches.
func ModuleData() (out [][2]uintptr) {
	for md := firstmoduledata; md != nil; md = md.next {
		out = append(out, [2]uintptr{md.data, md.edata}, [2]uintptr{md.bss, md.ebss})
	}
	return out
}

// ModulePointers is like ModuleData, with the address of a bitmap for each part:
// a bit for each word, which is set if the garbage collector takes the word for
// a pointer.
func ModulePointers() (out [][3]uintptr) {
	for md := firstmoduledata; md != nil; md = md.next {
		out = append(out, [3]uintptr{md.data, md.edata, uintptr(unsafe.Pointer(md.gcdatamask.bytedata))},
			[3]uintptr{md.bss, md.ebss, uintptr(unsafe.Pointer(md.gcbssmask.bytedata))})
	}
	return out
}

// Variables returns the parts of memory with all package-level variables, also
// those without pointers, but not that for the code of patches. mods are the
// patches.
func Variables(mods []*CodeModule) (out [][2]uintptr) {
	pool, end := mmap.Pool()
	for md := firstmoduledata; md != nil; md = md.next {
		out = append(out, [2]uintptr{md.data, md.edata}, [2]uintptr{md.bss, md.ebss})
		if md.noptrbss <= pool && end <= md.enoptrbss {
			out = append(out, [2]uintptr{md.noptrbss, pool}, [2]uintptr{end, md.enoptrbss})
		} else {
			out = append(out, [2]uintptr{md.noptrbss, md.enoptrbss})
		}
		from, to := md.noptrdata, md.enoptrdata
		if i := slices.IndexFunc(mods, func(m *CodeModule) bool { return m.module == md }); i >= 0 {
			from += uintptr(mods[i].noPtrTypeDataLen + mods[i].noPtrItabDataLen) // types are not variables
			to = from + uintptr(mods[i].noPtrDataLen)
		}
		out = append(out, [2]uintptr{from, to})
	}
	return out
}

// TypeLists returns the parts of the heap with the lists of all types that the
// runtime has from Go 1.27 on, one for each module.
func TypeLists(symPtr map[string]uintptr) (out [][2]uintptr) {
	entry := symPtr["runtime.moduleTypelinks"]
	if entry == 0 {
		return nil
	}
	closure := &entry
	list := *(*func(*moduledata) []*_type)(unsafe.Pointer(&closure))
	for md := firstmoduledata; md != nil; md = md.next {
		if types := list(md); cap(types) > 0 {
			p := uintptr(unsafe.Pointer(unsafe.SliceData(types)))
			out = append(out, [2]uintptr{p, p + uintptr(cap(types))*constants.PtrSize})
		}
	}
	return out
}

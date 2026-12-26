package link

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

// This file is a hotgraft addition. It finds the program's own type
// descriptors and itabs for the symbol names in an object.
//
// The linker leaves type symbols out of the symbol table, and the name reflect
// gives a type says less than its symbol: two functions can each declare a
// type row (main.row·1 and main.row·2), next to one of the package
// (main.row), and all three are "main.row" to reflect. The compiler puts a
// hash of the full name in every descriptor, though.

// hostTypes are the types of the running program. RegSymbol sets it.
var hostTypes struct {
	byHash map[uint32][]*_type
	// whole are the types whose methods are all there, and those of every
	// type that reflection can reach from them (see methods.go).
	whole map[*_type]bool
	// hidden are types that new code must not use, see HideTypes.
	hidden map[*_type]bool
}

// HideTypes makes the types at typs unknown by name, so that a patch brings its
// own if it has any. That is for types that only compiled code refers to.
func HideTypes(typs []uintptr) (undo func()) {
	was := maps.Clone(hostTypes.hidden)
	if hostTypes.hidden == nil {
		hostTypes.hidden = map[*_type]bool{}
	}
	for _, p := range typs {
		hostTypes.hidden[(*_type)(adduintptr(p, 0))] = true
	}
	return func() { hostTypes.hidden = was }
}

// typeHash is the hash the compiler puts in the descriptor of the type with
// this symbol name, without its "type:" (cmd/compile/internal/types.TypeHash,
// the same from Go 1.25 to 1.28).
func typeHash(name string) uint32 {
	h := sha256.Sum256([]byte(name))
	h[0] ^= 0xff
	return binary.LittleEndian.Uint32(h[:])
}

// registerHostTypes fills hostTypes with every type that the runtime knows,
// and those they refer to.
func registerHostTypes(symPtr map[string]uintptr) {
	hostTypes.byHash = map[uint32][]*_type{}
	hostTypes.whole = map[*_type]bool{}
	seen := map[*_type]bool{}
	var visit func(t *_type)
	visit = func(t *_type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		if !isNoalg(t) {
			hostTypes.byHash[t.hash] = append(hostTypes.byHash[t.hash], t)
		}
		eachChild(t, visit)
	}
	eachTypelink(firstmoduledata, visit)
	// An interface type without a name is not among them.
	eachItab(func(it *itab) {
		visit(it._type)
		visit(&it.inter.typ)
	})
	for name, addr := range symPtr {
		// See internal/abi.TypeAssert and InterfaceSwitch.
		if strings.Contains(name, "..typeAssert.") {
			visit(*(**_type)(adduintptr(addr, constants.PtrSize)))
		} else if strings.Contains(name, "..interfaceSwitch.") {
			n := *(*int)(adduintptr(addr, constants.PtrSize))
			for i := range n {
				visit(*(**_type)(adduintptr(addr, (2+i)*constants.PtrSize)))
			}
		}
	}
}

// findHostType returns the program's type with this symbol name (without its
// "type:"), nil if it has none.
func findHostType(name string) *_type {
	for _, t := range hostTypes.byHash[typeHash(name)] {
		if fits(t, name) && !hostTypes.hidden[t] {
			return t
		}
	}
	return nil
}

// HostType returns the address of the program's type descriptor with this
// symbol name ("type:*main.T"), 0 if it has none. RegSymbol has to run before.
func HostType(name string) uintptr {
	return uintptr(unsafe.Pointer(findHostType(strings.TrimPrefix(name, constants.TypePrefix))))
}

// fits tells a type from another whose name has the same hash by chance.
func fits(t *_type, name string) bool {
	for _, k := range []struct {
		prefix string
		kind   reflect.Kind
	}{
		{"*", reflect.Pointer}, {"[]", reflect.Slice}, {"[", reflect.Array}, {"map[", reflect.Map}, {"func(", reflect.Func},
		{"chan ", reflect.Chan}, {"<-chan ", reflect.Chan}, {"chan<- ", reflect.Chan},
		{"struct {", reflect.Struct}, {"interface {", reflect.Interface},
	} {
		if strings.HasPrefix(name, k.prefix) {
			return t.Kind() == k.kind && t.tflag&tflagNamed == 0
		}
	}
	base, _, _ := strings.Cut(t.Name(), "[")
	return t.tflag&tflagNamed != 0 && strings.Contains(name, base)
}

// isNoalg reports whether t is a type the compiler made for itself without
// the functions to compare and hash its values, as for the array of a slice
// literal. Its symbol has another name (type:noalg.[8]string), and it must not
// stand in for the real one.
func isNoalg(t *_type) bool { return t.equal == nil && comparable_(t) }

func comparable_(t *_type) bool {
	switch t.Kind() {
	case reflect.Func, reflect.Map, reflect.Slice:
		return false
	case reflect.Array:
		return comparable_(rtypeOf(t.Elem()))
	case reflect.Struct:
		for _, f := range structFields(t) {
			if !comparable_(f.typ) {
				return false
			}
		}
	}
	return true
}

// structType and structField are those of internal/abi.
type structType struct {
	_type
	pkgPath name
	fields  []structField
}

type structField struct {
	name   name
	typ    *_type
	offset uintptr
}

func structFields(t *_type) []structField { return (*structType)(unsafe.Pointer(t)).fields }

// methods returns the methods of a type other than an interface.
func (t *_type) methods() []method {
	if t.tflag&tflagUncommon == 0 || t.Kind() == reflect.Interface {
		return nil
	}
	return t.uncommon().methods()
}

// eachChild calls f with the types that reflection can get at from t. They are
// those that t's descriptor refers to, as in cmd/link's deadcode. It can pass
// nil for one that the linker left out.
func eachChild(t *_type, f func(*_type)) {
	if t.ptrToThis != 0 {
		f(t.typeOff(t.ptrToThis))
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
		f(rtypeOf(t.Elem()))
	case reflect.Map:
		f(rtypeOf(t.Key()))
		f(rtypeOf(t.Elem()))
	case reflect.Func:
		for i := range t.NumIn() {
			f(rtypeOf(t.In(i)))
		}
		for i := range t.NumOut() {
			f(rtypeOf(t.Out(i)))
		}
	case reflect.Struct:
		for _, fd := range structFields(t) {
			f(fd.typ)
		}
	case reflect.Interface:
		for _, m := range (*interfacetype)(unsafe.Pointer(t)).mhdr {
			f(t.typeOff(m.ityp))
		}
	}
	for _, m := range t.methods() {
		f(t.typeOff(m.mtyp))
	}
}

// eachItab calls f with the itabs the runtime knows: those of the program, of
// patches, and those made while it ran.
func eachItab(f func(*itab)) {
	table := (*itabTableType)(loadp(unsafe.Pointer(itabTablePtr)))
	for i := range table.size {
		if it := (*itab)(loadp(add(unsafe.Pointer(&table.entries), i*constants.PtrSize))); it != nil {
			f(it)
		}
	}
}

// fromHost puts the address of the type or itab with this symbol name in
// symPtr, if the program has it.
func (linker *Linker) fromHost(name string, symPtr map[string]uintptr) {
	if !linker.useHostTypes || symPtr[name] != 0 {
		return
	}
	if isTypeName(name) {
		if t := findHostType(strings.TrimPrefix(name, constants.TypePrefix)); t != nil {
			symPtr[name] = uintptr(unsafe.Pointer(t))
		}
	} else if isItabName(name) {
		if it := linker.findItab(name, symPtr); it != nil {
			symPtr[name] = uintptr(unsafe.Pointer(it))
		}
	}
}

// findItab returns the itab with this symbol name (go:itab.T,I) if there is
// one. It has to be that one also if it was made at run time: comparing two
// interface values compares their itabs.
func (linker *Linker) findItab(name string, symPtr map[string]uintptr) *itab {
	if linker.itabs == nil {
		linker.itabs = map[[2]uintptr]*itab{}
		eachItab(func(it *itab) {
			if it.fun[0] != 0 { // 0: the type does not implement the interface
				linker.itabs[[2]uintptr{uintptr(unsafe.Pointer(it._type)), uintptr(unsafe.Pointer(it.inter))}] = it
			}
		})
	}
	name = strings.TrimPrefix(name, constants.ItabPrefix)
	for i := range len(name) {
		if name[i] != ',' { // there can be more of them in the types' names
			continue
		}
		typ, inter := constants.TypePrefix+name[:i], constants.TypePrefix+name[i+1:]
		linker.fromHost(typ, symPtr)
		linker.fromHost(inter, symPtr)
		if symPtr[typ] != 0 && symPtr[inter] != 0 {
			return linker.itabs[[2]uintptr{symPtr[typ], symPtr[inter]}]
		}
	}
	return nil
}

// RestartError is a patch that would not behave like the same code in a
// program started anew.
type RestartError struct{ Reason string }

func (e *RestartError) Error() string { return e.Reason }

// sortTypes lays the type descriptors of the patch out as cmd/link does, sorted
// by what reflect calls them: reflect looks for the types that it is to make
// (FuncOf, or the type of a method value) with a binary search. If it has made
// one of the new types already, there would be two of it, so that is an error.
func (linker *Linker) sortTypes(symPtr map[string]uintptr) error {
	type entry struct {
		sym  *obj.Sym
		name string
		data []byte
	}
	var types []entry
	for name, sym := range linker.SymMap {
		if isTypelink(sym) && sym.Offset != constants.InvalidOffset {
			o := linker.ObjSymbolMap[name]
			types = append(types, entry{sym, linker.typeString(o), linker.NoPtrTypeData[sym.Offset:][:len(o.Data)]})
		}
	}
	slices.SortFunc(types, func(a, b entry) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.sym.Name, b.sym.Name))
	})
	made := map[string]bool{}
	if linker.useHostTypes {
		eachReflectType(symPtr, func(t *_type) { made[t.String()] = true })
	}
	sorted := make([]byte, constants.PtrSize, len(linker.NoPtrTypeData))
	for _, t := range types {
		if made[t.name] && !strings.HasPrefix(t.sym.Name, constants.TypePrefix+"noalg.") {
			return &RestartError{"the program has already made the type " + t.name + " with reflect"}
		}
		offset := len(sorted)
		sorted = append(sorted, t.data...)
		bytearrayAlign(&sorted, constants.PtrSize)
		for i := range t.sym.Reloc {
			t.sym.Reloc[i].Offset += offset - t.sym.Offset
		}
		t.sym.Offset = offset
	}
	linker.NoPtrTypeData = sorted
	return nil
}

// typeString returns the name that reflect gives the type with this symbol.
func (linker *Linker) typeString(o *obj.ObjSymbol) string {
	for _, r := range o.Reloc {
		if r.Offset == int(unsafe.Offsetof(_type{}.str)) {
			s := decodeName(linker.ObjSymbolMap[r.SymName].Data)
			if tflag(o.Data[unsafe.Offsetof(_type{}.tflag)])&tflagExtraStar != 0 {
				s = s[1:]
			}
			return s
		}
	}
	return ""
}

// eachReflectType calls f with the types in reflect's caches, which are those
// it was asked to make: some of them are of the program.
func eachReflectType(symPtr map[string]uintptr, f func(*_type)) {
	var guarded struct { // funcLookupCache and structLookupCache
		sync.Mutex
		m sync.Map
	}
	for name, offset := range map[string]uintptr{
		"reflect.ptrMap": 0, "reflect.lookupCache": 0,
		"reflect.funcLookupCache": unsafe.Offsetof(guarded.m), "reflect.structLookupCache": unsafe.Offsetof(guarded.m),
	} {
		if symPtr[name] == 0 {
			continue
		}
		(*sync.Map)(unsafe.Pointer(symPtr[name] + offset)).Range(func(_, v any) bool {
			// A pointer to a struct that starts with the type, or a list.
			ts := reflect.ValueOf(v)
			if ts.Kind() == reflect.Pointer {
				f((*_type)(ts.UnsafePointer()))
				return true
			}
			for i := range ts.Len() {
				t := ts.Index(i)
				if t.Kind() == reflect.Interface {
					t = t.Elem()
				}
				f((*_type)(t.UnsafePointer()))
			}
			return true
		})
	}
}

// decodeName returns the name in data, laid out as in internal/abi.Name.
func decodeName(data []byte) string {
	n, shift := 0, 0
	for i := 1; i < len(data); i++ {
		n |= int(data[i]&0x7f) << shift
		shift += 7
		if data[i]&0x80 == 0 {
			return string(data[i+1 : min(i+1+n, len(data))])
		}
	}
	return ""
}

// offsetOf returns what an offset to a type outside the module is in the
// module. The runtime looks offsets up in typemap before it adds them to the
// module's address, so any will do that no type of the module has: an odd one.
func (cm *CodeModule) offsetOf(t uintptr) typeOff {
	if cm.typeOffs == nil {
		cm.typeOffs = map[uintptr]typeOff{}
	}
	off, ok := cm.typeOffs[t]
	if !ok {
		off = typeOff(2*len(cm.typeOffs) + 1)
		cm.typeOffs[t] = off
	}
	return off
}

// newTypemap returns a map like m, whose key depends on the Go version.
func newTypemap[K comparable](m map[K]*_type, size int) map[K]*_type { return make(map[K]*_type, size) }

// setTypemap makes the module's typemap. The runtime would make one, to
// replace types of the module that the program has as well. There are none: the
// loader looked for each. The runtime wants an entry for each of the others.
func (linker *Linker) setTypemap(codeModule *CodeModule) {
	md := codeModule.module
	md.typemap = newTypemap(md.typemap, len(codeModule.typeOffs))
	for name, sym := range linker.SymMap {
		if isTypeName(name) && sym.Offset != constants.InvalidOffset {
			p := uintptr(codeModule.dataBase + sym.Offset)
			md.typemap[typemapKey(md, typeOff(p-md.types))] = (*_type)(unsafe.Pointer(p))
		}
	}
	for p, off := range codeModule.typeOffs {
		md.typemap[typemapKey(md, off)] = (*_type)(unsafe.Pointer(p))
	}
}

package link

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
)

// This file is a hotgraft addition. The linker leaves a method out of the
// program if nothing can call it: the type is never converted to an interface,
// or no code calls an interface method of that name and type. The method's
// entry in the type descriptor then has no function, and may have no type. A
// patch can change that: the first fmt.Println of a type finds its String
// method missing. So, before new code runs, the methods it makes reachable are
// loaded and entered in the program's own descriptors, by the rules by which
// the linker decides what to keep (cmd/link/internal/ld/deadcode.go).
//
// One rule needs no work here: the loader calls reflect.Type.Method, so the
// linker keeps all exported methods of the types that the program itself
// converts to an interface. See _Dummy in linkname.1.23.go.

// pruned is the entry of a method that the linker left out.
const pruned = -1

// fill is such a method, and the symbols that belong in its entry.
type fill struct {
	entry          *method
	mtyp, ifn, tfn string
}

// typeWalk collects what the symbols of a linker make reachable.
type typeWalk struct {
	*Linker
	symPtr  map[string]uintptr
	symbols map[string]bool   // the ones looked at
	types   map[string]bool   // converted to an interface, by symbol name
	host    map[*_type]bool   // the same, for descriptors that are in memory
	methods map[string]bool   // names of unexported interface methods in use
	filled  map[*method]bool  // in Linker.fills or Linker.missing
	inters  map[string]bool   // unexported methods of the program's interface types, with their package
	byHash  map[uint32]string // the type symbols of the objects
}

// completeTypes adds the methods to the linker that the symbols added so far
// make reachable in types of the program. Those in none of the objects go to
// linker.missing.
func (linker *Linker) completeTypes(symPtr map[string]uintptr) error {
	if !linker.useHostTypes {
		return nil
	}
	if linker.walk == nil {
		linker.walk = &typeWalk{Linker: linker, symPtr: symPtr, symbols: map[string]bool{}, types: map[string]bool{},
			host: map[*_type]bool{}, methods: map[string]bool{}, filled: map[*method]bool{}, inters: map[string]bool{}}
		for _, types := range hostTypes.byHash {
			for _, t := range types {
				if t.Kind() != reflect.Interface {
					continue
				}
				in := (*interfacetype)(unsafe.Pointer(t))
				for _, m := range in.mhdr {
					if n := t.nameOff(m.name); !isExported(n.Name()) {
						linker.walk.inters[methodPkg(t, n, obj.Name{Bytes: in.pkgpath.bytes})+"."+n.Name()] = true
					}
				}
			}
		}
	}
	w := linker.walk
	for {
		var next []string
		for name, sym := range linker.SymMap {
			if !w.symbols[name] && sym.Offset != constants.InvalidOffset {
				next = append(next, name)
			}
		}
		if len(next) == 0 {
			return nil
		}
		for _, name := range next {
			w.symbols[name] = true
			if err := w.symbol(name, linker.SymMap[name]); err != nil {
				return err
			}
		}
	}
}

// symbol looks at one that is part of the patch.
func (w *typeWalk) symbol(name string, sym *obj.Sym) error {
	if strings.HasPrefix(name, layoutPrefix) || strings.HasPrefix(name, methodPrefix) {
		// The program may have converted values of the type to an interface,
		// and reflection gets from there to the new fields, or what the new
		// method returns.
		for _, r := range sym.Reloc {
			if isTypeName(r.SymName) {
				if err := w.objectType(r.SymName); err != nil {
					return err
				}
			}
		}
	}
	if isTypeName(name) {
		// A type assertion to a new interface type calls no method, but it
		// needs to know the types of those that a value has.
		if o := w.ObjSymbolMap[name]; o != nil && descriptorKind(o) == reflect.Interface {
			for _, r := range o.Reloc {
				if n := w.ObjSymbolMap[r.SymName]; n != nil && strings.HasPrefix(r.SymName, constants.TypeNameDataPrefix) {
					if err := w.method(decodeName(n.Data)); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, r := range sym.Reloc {
		var err error
		switch r.Type {
		case reloctype.R_USEIFACE:
			err = w.converted(r.SymName)
		case reloctype.R_USEIFACEMETHOD:
			// The method at that offset in the interface type.
			w.fromHost(r.SymName, w.symPtr)
			if p := w.symPtr[r.SymName]; p != 0 {
				t := (*_type)(unsafe.Pointer(p))
				err = w.method(t.nameOff((*imethod)(adduintptr(p, r.Add)).name).Name())
			}
		case reloctype.R_USENAMEDMETHOD:
			if n := w.ObjSymbolMap[r.SymName]; n != nil {
				err = w.method(string(n.Data))
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// converted is for a type that the patch converts to an interface, or for the
// type of an itab.
func (w *typeWalk) converted(name string) error {
	if isTypeName(name) {
		return w.objectType(name)
	}
	w.fromHost(name, w.symPtr)
	if p := w.symPtr[name]; p != 0 {
		return w.memoryType((*itab)(unsafe.Pointer(p))._type)
	}
	if o := w.ObjSymbolMap[name]; o != nil {
		for _, r := range o.Reloc {
			if r.Offset == int(unsafe.Offsetof(itab{}._type)) {
				return w.objectType(r.SymName)
			}
		}
	}
	return nil
}

// objectType makes the methods callable of the type with this symbol name and
// of those that reflection can get at from it. A type that is new has all its
// methods: its descriptor refers to them.
func (w *typeWalk) objectType(name string) error {
	if w.types[name] {
		return nil
	}
	w.types[name] = true
	w.fromHost(name, w.symPtr)
	if p := w.symPtr[name]; p != 0 {
		return w.memoryType((*_type)(unsafe.Pointer(p)))
	}
	if o := w.ObjSymbolMap[name]; o != nil {
		for _, r := range o.Reloc {
			if isTypeName(r.SymName) {
				if err := w.objectType(r.SymName); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// memoryType is objectType for one of the program or of an earlier patch. An
// unexported method can only be called through an interface type that has it.
func (w *typeWalk) memoryType(t *_type) (err error) {
	if w.host[t] || hostTypes.whole[t] {
		return nil
	}
	w.host[t] = true
	for i := range t.methods() {
		if n := t.methods()[i].fullName(t); isExported(n.name) || w.inters[n.pkg+"."+n.name] || w.callable(n) {
			if err := w.fill(t, i); err != nil {
				return err
			}
		}
	}
	eachChild(t, func(c *_type) {
		if c != nil && err == nil {
			err = w.memoryType(c)
		}
	})
	return err
}

// method makes the unexported methods with this name callable, in every type.
func (w *typeWalk) method(name string) error {
	if isExported(name) || w.methods[name] {
		return nil
	}
	w.methods[name] = true
	for _, types := range hostTypes.byHash {
		for _, t := range types {
			for i := range t.methods() {
				if m := &t.methods()[i]; m.pruned() && w.callable(m.fullName(t)) {
					if err := w.fill(t, i); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// callable reports whether the patch may call the unexported method. Only code
// of the package itself can, so there is an object of it.
func (w *typeWalk) callable(n methodName) bool { return w.methods[n.name] && w.Packages[n.pkg] != nil }

func (m *method) pruned() bool { return m.mtyp == pruned || m.ifn == pruned || m.tfn == pruned }

// fill adds the i'th method of t to the linker, if it was left out.
func (w *typeWalk) fill(t *_type, i int) error {
	m := &t.methods()[i]
	if !m.pruned() || w.filled[m] {
		return nil
	}
	w.filled[m] = true
	if w.byHash == nil {
		w.byHash = map[uint32]string{}
		for name, o := range w.ObjSymbolMap {
			if n, ok := strings.CutPrefix(name, constants.TypePrefix); ok && isTypeName(name) && !o.Weak && !strings.HasPrefix(n, "noalg.") {
				w.byHash[typeHash(n)] = name
			}
		}
	}
	name, ok := w.byHash[t.hash]
	if !ok || !fits(t, strings.TrimPrefix(name, constants.TypePrefix)) {
		for _, pkg := range packagesOf(t) {
			w.missing = append(w.missing, constants.TypePrefix+obj.PathToPrefix(pkg)+"."+t.String())
		}
		if len(packagesOf(t)) == 0 {
			return &RestartError{"the program was linked without the methods of " + t.String()}
		}
		return nil
	}
	var refs []obj.Reloc // three for each method
	for _, r := range w.ObjSymbolMap[name].Reloc {
		if r.Type == reloctype.R_METHODOFF {
			refs = append(refs, r)
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Offset < refs[j].Offset })
	if len(refs) != 3*len(t.methods()) {
		return &RestartError{fmt.Sprintf("%s has %d methods in the program and %d in its package", t.String(), len(t.methods()), len(refs)/3)}
	}
	f := fill{m, refs[3*i].SymName, refs[3*i+1].SymName, refs[3*i+2].SymName}
	for _, name := range []string{f.mtyp, f.ifn, f.tfn} {
		w.fromHost(name, w.symPtr)
		if _, ok := w.ObjSymbolMap[name]; ok {
			if _, err := w.addSymbol(name, w.symPtr); err != nil {
				return err
			}
		} else if _, ok := w.SymMap[name]; !ok {
			w.SymMap[name] = &obj.Sym{Name: name, Offset: constants.InvalidOffset}
		}
	}
	w.fills = append(w.fills, f)
	return nil
}

// packagesOf returns the packages one of which has the methods of t. An
// instance of a generic type, and a struct type without a name, are in those
// that use them.
func packagesOf(t *_type) (pkgs []string) {
	for t.Kind() == reflect.Pointer && t.tflag&tflagNamed == 0 {
		t = rtypeOf(t.Elem())
	}
	add := func(pkg string) {
		if pkg != "" && !slices.Contains(pkgs, pkg) {
			pkgs = append(pkgs, pkg)
		}
	}
	add(t.PkgPath())
	if t.Kind() == reflect.Struct && t.tflag&tflagNamed == 0 {
		for i := range t.NumField() {
			f := t.Field(i)
			add(f.PkgPath)
			if f.Anonymous {
				for _, p := range packagesOf(rtypeOf(f.Type)) {
					add(p)
				}
			}
		}
	}
	// The type arguments have their full names in it.
	if _, args, ok := strings.Cut(t.Name(), "["); ok {
		for _, a := range strings.FieldsFunc(args, func(r rune) bool { return strings.ContainsRune("[]*, ()", r) }) {
			if i := strings.LastIndexByte(a, '/'); strings.Contains(a[i+1:], ".") {
				pkg, _, _ := strings.Cut(a[i+1:], ".")
				add(a[:i+1] + pkg)
			}
		}
	}
	return pkgs
}

func descriptorKind(o *obj.ObjSymbol) reflect.Kind {
	if at := unsafe.Offsetof(_type{}.kind); uintptr(len(o.Data)) > at {
		return reflect.Kind(o.Data[at] & (1<<5 - 1)) // abi.KindMask
	}
	return reflect.Invalid
}

// hostTypemap keeps the program's typemap from the garbage collector, which
// does not look at module data. hostTypeOffs is how many entries of it are
// for types of patches.
var (
	hostTypemap  unsafe.Pointer
	hostTypeOffs = map[*_type]typeOff{}
)

// hostTypeOff returns an offset for t in the program's own module data.
func hostTypeOff(t *_type) typeOff {
	md := firstmoduledata
	if p := uintptr(unsafe.Pointer(t)); p >= md.types && p < md.etypes {
		return typeOff(p - md.types)
	}
	if off, ok := hostTypeOffs[t]; ok {
		return off
	}
	// Other goroutines read the map, so it cannot change.
	next := newTypemap(md.typemap, len(md.typemap)+1)
	if md.typemap == nil {
		eachTypelink(md, func(tl *_type) { next[typemapKey(md, typeOff(uintptr(unsafe.Pointer(tl))-md.types))] = tl })
	}
	maps.Copy(next, md.typemap)
	off := typeOff(2*len(hostTypeOffs) + 1) // see offsetOf
	hostTypeOffs[t] = off
	next[typemapKey(md, off)] = t
	hostTypemap = *(*unsafe.Pointer)(unsafe.Pointer(&next))
	atomicstorep(unsafe.Pointer(&md.typemap), hostTypemap)
	return off
}

// hostTextOff returns the offset of a function in the program's own module
// data. The runtime adds it to the address of the program's code, so it can
// lead to a patch as well: the code pool comes after the code.
func hostTextOff(p uintptr) (textOff, error) {
	md := firstmoduledata
	if len(md.textsectmap) > 1 {
		return 0, errors.New("the program's code is in more than one section")
	}
	if p < md.text || p-md.text >= math.MaxUint32 {
		return 0, errors.New("the code of the patch is too far from the program's")
	}
	return textOff(uint32(p - md.text)), nil
}

// fillMethods enters the methods of linker.fills in the program's types. The
// module has to be ready to run.
func (linker *Linker) fillMethods(symbolMap, symPtr map[string]uintptr) error {
	if len(linker.fills) > 0 {
		if err := linker.fillEntries(symbolMap, symPtr["runtime.unreachableMethod"]); err != nil {
			return &RestartError{"methods the program was linked without can't be added: " + err.Error()}
		}
	}
	if linker.walk != nil {
		maps.Copy(hostTypes.whole, linker.walk.host)
	}
	return nil
}

func (linker *Linker) fillEntries(symbolMap map[string]uintptr, unreachable uintptr) error {
	entries := make([]method, len(linker.fills))
	lo, hi := ^uintptr(0), uintptr(0)
	for i, f := range linker.fills {
		e := &entries[i]
		*e = *f.entry
		var err1, err2 error
		if e.mtyp == pruned {
			e.mtyp = hostTypeOff((*_type)(unsafe.Pointer(symbolMap[f.mtyp])))
		}
		if e.ifn == pruned {
			e.ifn, err1 = hostTextOff(symbolMap[f.ifn])
		}
		if e.tfn == pruned {
			e.tfn, err2 = hostTextOff(symbolMap[f.tfn])
		}
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		p := uintptr(unsafe.Pointer(f.entry))
		lo, hi = min(lo, p), max(hi, p+unsafe.Sizeof(method{}))
	}
	protect, err := mmap.Unprotect(lo, hi-lo)
	if err != nil {
		return err
	}
	for i, f := range linker.fills {
		// The type last: with it, the method exists for a type assertion.
		atomic.StoreInt32((*int32)(&f.entry.ifn), int32(entries[i].ifn))
		atomic.StoreInt32((*int32)(&f.entry.tfn), int32(entries[i].tfn))
		atomic.StoreInt32((*int32)(&f.entry.mtyp), int32(entries[i].mtyp))
	}
	if err := protect(); err != nil {
		return err
	}

	// Itabs made before have the function that ends the program instead of the
	// method. The lock is for one that is being made just now.
	lock(itabLock)
	unlock(itabLock)
	eachItab(func(it *itab) {
		if err != nil || it.fun[0] == 0 {
			return
		}
		for i, im := range it.inter.mhdr {
			fun := (*uintptr)(add(unsafe.Pointer(&it.fun), uintptr(i)*constants.PtrSize))
			if *fun != unreachable {
				continue
			}
			to := it.method(im)
			if to == 0 || to == unreachable {
				continue
			}
			var protect func() error
			if protect, err = mmap.Unprotect(uintptr(unsafe.Pointer(fun)), constants.PtrSize); err != nil {
				return
			}
			atomic.StoreUintptr(fun, to)
			if err = protect(); err != nil {
				return
			}
		}
	})
	return err
}

// method returns the function that the itab's type, one of the program, has for
// a method of the interface; 0 if there is none. See runtime.itabInit.
func (it *itab) method(im imethod) uintptr {
	inter, t := &it.inter.typ, it._type
	name, typ, pkg := inter.nameOff(im.name), inter.typeOff(im.ityp), it.inter.pkgpath.bytes
	for _, m := range t.methods() {
		n := t.nameOff(m.name)
		if m.ifn != pruned && n.Name() == name.Name() && t.typeOff(m.mtyp) == typ &&
			(isExported(n.Name()) || m.fullName(t).pkg == methodPkg(inter, name, obj.Name{Bytes: pkg})) {
			return firstmoduledata.text + uintptr(uint32(m.ifn))
		}
	}
	return 0
}

// methodName is a method's name and, if it is not exported, its package.
type methodName struct{ pkg, name string }

func (m *method) fullName(t *_type) methodName {
	n := t.nameOff(m.name)
	if isExported(n.Name()) {
		return methodName{name: n.Name()}
	}
	return methodName{methodPkg(t, n, t.nameOff(t.uncommon().pkgPath)), n.Name()}
}

// methodPkg returns the package of an unexported method of t: its name can say
// so, otherwise it is that of the type.
func methodPkg(t *_type, name, pkg obj.Name) string {
	const hasTag, hasPkg = 1 << 1, 1 << 2 // internal/abi.Name
	if flags := *name.Bytes; flags&hasPkg != 0 {
		p := unsafe.Pointer(name.Bytes)
		skip := func(at uintptr) uintptr { // a length and as many bytes
			n, shift := uintptr(0), 0
			for {
				b := *(*byte)(add(p, at))
				at++
				n |= uintptr(b&0x7f) << shift
				shift += 7
				if b&0x80 == 0 {
					return at + n
				}
			}
		}
		at := skip(1)
		if flags&hasTag != 0 {
			at = skip(at)
		}
		var off nameOff
		copy((*[4]byte)(unsafe.Pointer(&off))[:], (*[4]byte)(add(p, at))[:])
		pkg = t.nameOff(off)
	}
	if pkg.Bytes == nil {
		return ""
	}
	return pkg.Name()
}

func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

package obj

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/archive"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// Dynamic is what a package's object says about how the program can come by
// methods other than by calling them: a hotgraft addition.
type Dynamic struct {
	// Interfaces are the descriptors of the interface types with methods that
	// the package refers to, and Names the symbols they name methods by.
	Interfaces, Names map[string]*ObjSymbol
	// ByName are the package's functions that look up methods by a name (or
	// number) known at run time only. Named has the names known already.
	ByName, Named []string
	// ByValue are those of ByName of which only calls of
	// reflect.Value.MethodByName and of methods of reflect.Type are seen. For
	// each it has the places in the descriptor of reflect.Type where the
	// latter are: if one is Method, the function finds methods in that way too.
	ByValue map[string][]int
	// OfType are the functions that call methods of reflect.Type, by the same
	// places, and Lists those that call a function named Methods, by its name,
	// which starts with reflect.Value.Methods. With these a function can range
	// over the methods of a type, and the compiler does not mark it.
	// Wrappers are those of them that the compiler wrote.
	OfType   map[int][]string
	Lists    map[string][]string
	Wrappers []string
	// Refers are functions and variables of other packages that it names,
	// as go:linkname makes it do, instead of importing them.
	Refers []string
}

// kindOffset is where a type descriptor has its kind (internal/abi.Type.Kind_).
const kindOffset = 23

// IsInterface reports whether s is the descriptor of an interface type.
func (s *ObjSymbol) IsInterface() bool {
	return len(s.Data) > kindOffset && reflect.Kind(s.Data[kindOffset]&31) == reflect.Interface
}

// ReadDynamic reads that from a compiled package. It takes a small part of the
// time it takes to read all symbols.
func ReadDynamic(file string) (*Dynamic, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	a, err := archive.Parse(f, false)
	if err != nil {
		return nil, err
	}
	d := &Dynamic{Interfaces: map[string]*ObjSymbol{}, Names: map[string]*ObjSymbol{}, ByValue: map[string][]int{}, OfType: map[int][]string{}, Lists: map[string][]string{}}
	for _, e := range a.Entries {
		if e.Type != archive.EntryGoObj {
			continue
		}
		data := make([]byte, e.Obj.Size)
		if _, err := f.ReadAt(data, e.Obj.Offset); err != nil {
			return nil, err
		}
		r := goobj.NewReaderFromBytes(data, false)
		if r == nil {
			return nil, errors.New("unknown object format")
		}
		d.read(r, numbersOf(e.Obj.TextHeader))
	}
	return d, nil
}

func (d *Dynamic) read(r *goobj.Reader, n numbers) {
	defs := uint32(r.NSym() + r.NHashed64def() + r.NHasheddef() + r.NNonpkgdef())
	// symbol returns a symbol without what only functions have.
	symbol := func(i uint32) *ObjSymbol {
		o := r.Sym(i)
		s := &ObjSymbol{Name: o.Name(r), Kind: int(o.Type()), Size: int64(o.Siz()), Data: r.Data(i)}
		for _, rel := range r.Relocs(i) {
			var name string
			if t := symRef2Index(rel.Sym(), r); t != InvalidIndex {
				name = r.Sym(t).Name(r)
			}
			s.Reloc = append(s.Reloc, Reloc{Offset: int(rel.Off()), Size: int(rel.Siz()), Type: n.reloc(int(rel.Type())), Add: int(rel.Add()), SymName: name})
		}
		return s
	}
	refs := map[goobj.SymRef]string{} // what functions of other packages are called here
	for i := range r.NRefName() {
		rn := r.RefName(i)
		refs[rn.Sym()] = rn.Name(r)
	}
	// nameOf returns the name of what a relocation refers to, "" if it has none.
	nameOf := func(ref goobj.SymRef) string {
		if t := symRef2Index(ref, r); t != InvalidIndex {
			return r.Sym(t).Name(r)
		}
		return refs[ref]
	}
	for i := range uint32(r.NNonpkgref()) {
		if name := r.Sym(defs + i).Name(r); !strings.ContainsAny(name, ":[") && !strings.HasPrefix(name, "runtime.") {
			d.Refers = append(d.Refers, name)
		}
	}
	for i := range defs {
		o := r.Sym(i)
		name := o.Name(r)
		if !strings.HasPrefix(name, "type:") {
			// The compiler writes functions for the methods of types that it
			// has only for generic code, and wrappers of the reflect package's
			// own Method and MethodByName: those look up nothing.
			if strings.HasPrefix(name, "go.shape.") || strings.HasPrefix(name, "go:") ||
				o.Dupok() && (strings.HasSuffix(name, ".Method") || strings.HasSuffix(name, ".MethodByName")) {
				continue
			}
			if symkind.IsText(int(o.Type())) {
				d.lookups(name, o, r.Relocs(i), n, nameOf)
			}
			if strings.Contains(name, "[") {
				continue // it also marks calls of an interface's methods in generic code
			}
			for _, rel := range r.Relocs(i) {
				if n.reloc(int(rel.Type())) != reloctype.R_USENAMEDMETHOD {
					continue
				}
				if t := symRef2Index(rel.Sym(), r); t < defs {
					d.Named = append(d.Named, string(bytes.TrimRight(r.Data(t), "\x00")))
				}
			}
			continue
		}
		data := r.Data(i)
		if strings.HasPrefix(name, "type:.") || strings.HasPrefix(name, "type:go.shape.") || !(&ObjSymbol{Data: data}).IsInterface() {
			continue
		}
		s := symbol(i)
		d.Interfaces[name] = s
		for _, rel := range r.Relocs(i) {
			if t := symRef2Index(rel.Sym(), r); t < defs {
				if n := r.Sym(t).Name(r); strings.HasPrefix(n, "type:.namedata.") && d.Names[n] == nil {
					d.Names[n] = symbol(t)
				}
			}
		}
	}
}

// lookups finds out how the function name, which is o, gets at the methods of
// types.
func (d *Dynamic) lookups(name string, o *goobj.Sym, relocs []goobj.Reloc, n numbers, nameOf func(goobj.SymRef) string) {
	byValue, other := false, false
	var places []int
	for i := range relocs {
		rel := &relocs[i]
		switch t := n.reloc(int(rel.Type())); {
		case t == reloctype.R_USEIFACEMETHOD:
			if nameOf(rel.Sym()) == "type:reflect.Type" {
				places = append(places, int(rel.Add()))
			} else {
				other = true // it can be an interface that reflect.Type implements
			}
		case rel.Siz() > 0: // or it is a mark for the linker
			switch f := nameOf(rel.Sym()); {
			case f == "reflect.Value.MethodByName":
				byValue = true
			case strings.HasSuffix(f, ".Methods"):
				d.Lists[f] = append(d.Lists[f], name)
			case strings.HasSuffix(f, ".Method") || strings.HasSuffix(f, ".MethodByName"):
				other = true
			}
		}
	}
	for _, p := range places {
		d.OfType[p] = append(d.OfType[p], name)
	}
	if o.Dupok() && strings.HasSuffix(name, ".Methods") {
		d.Wrappers = append(d.Wrappers, name)
	}
	if o.ReflectMethod() {
		d.ByName = append(d.ByName, name)
		if byValue && !other {
			d.ByValue[name] = places
		}
	}
}

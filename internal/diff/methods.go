package diff

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
)

// The process keeps the type descriptors it has: a method that a patch adds
// can be called, but type assertions, fmt, encoding/json and templates look
// for methods in the descriptor and don't find it there. This file compares
// method sets and finds out who could tell the difference.

// Methods is a method set: the type of each method by its name. The name of an
// unexported one follows the path of its package, as in "example.com/app.run".
type Methods map[string]string

// Exported reports whether name, a key of Methods, is an exported method.
func Exported(name string) bool { return !strings.Contains(name, ".") }

// Implements reports whether a type with method set m implements the interface
// whose methods are iface.
func (m Methods) Implements(iface Methods) bool {
	for name, typ := range iface {
		if m[name] != typ {
			return false
		}
	}
	return true
}

// MethodSets are the method sets of a type before and after a change.
type MethodSets struct{ Old, New Methods }

const (
	namedata   = "type:.namedata."
	importpath = "type:.importpath."
)

// methodSets returns the method sets of the types that are in both objects and
// whose methods differ, by the types' names ("*main.T"). It leaves out types
// for which own is true.
func methodSets(oldSyms, newSyms map[string]*obj.ObjSymbol, own func(name string) bool) map[string]MethodSets {
	var out map[string]MethodSets
	for name, n := range newSyms {
		if !strings.HasPrefix(name, "type:") || strings.HasPrefix(name, "type:.") || own(name) {
			continue
		}
		o, ok := oldSyms[name]
		if !ok || sameRefs(o, n) || n.IsInterface() {
			continue
		}
		sets := MethodSets{methods(o, oldSyms), methods(n, newSyms)}
		if len(sets.Old) == len(sets.New) && sets.New.Implements(sets.Old) {
			continue
		}
		if out == nil {
			out = map[string]MethodSets{}
		}
		out[strings.TrimPrefix(name, "type:")] = sets
	}
	return out
}

// SymbolPrefix returns what the symbols of a package begin with, before a dot.
func SymbolPrefix(pkgPath string) string { return obj.PathToPrefix(pkgPath) }

// MethodSymbol returns the symbol of a method: "*lib/a.T" and "M" give
// "lib/a.(*T).M". The name can be a key of Methods, which has a package if it is
// not exported.
func MethodSymbol(typ, name string) string {
	name = name[strings.LastIndexByte(name, '.')+1:]
	t, pointer := strings.CutPrefix(typ, "*")
	if !pointer || strings.HasPrefix(t, "struct {") {
		return typ + "." + name
	}
	end := len(t)
	if i := strings.IndexByte(t, '['); i >= 0 {
		end = i
	}
	i := strings.LastIndexByte(t[:end], '/') + 1
	i += strings.IndexByte(t[i:end], '.') + 1
	return t[:i] + "(*" + t[i:] + ")." + name
}

// sameRefs reports whether two symbols refer to the same names.
func sameRefs(a, b *obj.ObjSymbol) bool {
	if len(a.Reloc) != len(b.Reloc) {
		return false
	}
	for i, r := range a.Reloc {
		if r.SymName != b.Reloc[i].SymName {
			return false
		}
	}
	return true
}

// interfaceMethods is where the methods of an interface type can start in its
// descriptor: after an internal/abi.InterfaceType.
const interfaceMethods = 80

// methods returns the method set in the type descriptor s. syms has the names
// it refers to.
func methods(s *obj.ObjSymbol, syms map[string]*obj.ObjSymbol) Methods {
	pkg := ""
	names := map[int]string{} // by offset
	for _, r := range s.Reloc {
		if p, ok := strings.CutPrefix(r.SymName, importpath); ok {
			pkg = strings.TrimSuffix(p, ".")
		} else if strings.HasPrefix(r.SymName, namedata) {
			names[r.Offset] = r.SymName
		}
	}
	m := Methods{}
	for _, r := range s.Reloc {
		// The type of a method follows its name.
		name, ok := names[r.Offset-4]
		if ok && (r.Type == reloctype.R_METHODOFF || s.IsInterface() && r.Offset > interfaceMethods) {
			m[methodName(syms[name], pkg)] = strings.TrimPrefix(r.SymName, "type:")
		}
	}
	return m
}

// methodName decodes an internal/abi.Name for Methods. pkg is the package of
// an unexported name that does not say which it is from.
func methodName(s *obj.ObjSymbol, pkg string) string {
	if s == nil || len(s.Data) < 2 {
		return ""
	}
	n, w := binary.Uvarint(s.Data[1:])
	if w <= 0 || uint64(len(s.Data)) < 1+uint64(w)+n {
		return ""
	}
	name := string(s.Data[1+w : 1+uint64(w)+n])
	if s.Data[0]&1 != 0 { // exported
		return name
	}
	for _, r := range s.Reloc {
		if p, ok := strings.CutPrefix(r.SymName, importpath); ok {
			pkg = strings.TrimSuffix(p, ".")
		}
	}
	return pkg + "." + name
}

// Dynamic is what a compiled package can find methods by at run time.
type Dynamic struct {
	Interfaces map[string]Methods // the interface types it refers to, by name
	ByName     []string           // its functions that look methods up by any name
	Named      []string           // the methods it looks up by a fixed name
	Refers     []string           // what it names in packages it does not import (go:linkname)
}

// ReadDynamic reads that from the package's object or archive.
func ReadDynamic(file string) (*Dynamic, error) {
	o, err := obj.ReadDynamic(file)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", file, err)
	}
	d := &Dynamic{Interfaces: map[string]Methods{}, ByName: o.ByName, Named: o.Named, Refers: o.Refers}
	for name, s := range o.Interfaces {
		if m := methods(s, o.Names); len(m) > 0 {
			d.Interfaces[strings.TrimPrefix(name, "type:")] = m
		}
	}
	return d, nil
}

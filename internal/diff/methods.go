package diff

import (
	"encoding/binary"
	"fmt"
	"maps"
	"regexp"
	"slices"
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
type MethodSets struct {
	Old, New Methods
	// Moved are methods that are in both with the same type, but other
	// functions: the old ones, which the process has in the descriptor, don't
	// lead to the new ones.
	Moved []string
}

const (
	namedata   = "type:.namedata."
	importpath = "type:.importpath."
)

// noMethods matches the names of types that can't have methods, and neither can
// pointers to them.
var noMethods = regexp.MustCompile(`^(\*|\[|map\[|func\(|chan |<-chan |interface \{|\w*$)`)

// hasMethodSet reports whether name is the descriptor of a type that can have
// methods.
func hasMethodSet(name string) bool {
	typ, ok := strings.CutPrefix(name, "type:")
	return ok && !strings.HasPrefix(typ, ".") && !noMethods.MatchString(strings.TrimPrefix(typ, "*"))
}

// methodSets returns the method sets of the types that the process has from
// the old object or an earlier one, and whose methods are others in the new
// object, by the types' names ("*main.T").
func methodSets(oldSyms, newSyms map[string]*obj.ObjSymbol, gone Gone) map[string]MethodSets {
	var out map[string]MethodSets
	for name, n := range newSyms {
		if !hasMethodSet(name) || n.IsInterface() {
			continue
		}
		var sets MethodSets
		var code map[string][2]string
		if o, ok := oldSyms[name]; ok {
			if sameRefs(o, n) {
				continue
			}
			sets.Old, code = methods(o, oldSyms), methodCode(o, oldSyms)
		} else if d, ok := gone[name]; ok {
			sets.Old, code = d.Methods, d.Code
		} else {
			continue
		}
		sets.New = methods(n, newSyms)
		for m, f := range methodCode(n, newSyms) {
			if sets.Old[m] == sets.New[m] && code[m] != f {
				sets.Moved = append(sets.Moved, m)
			}
		}
		slices.Sort(sets.Moved)
		if len(sets.Old) == len(sets.New) && sets.New.Implements(sets.Old) && len(sets.Moved) == 0 {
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

// withoutMethods returns the descriptor s of a named type as it would be if the
// type had no methods. They are at its end, and an internal/abi.UncommonType
// says where they start and how many there are. If that does not fit, it
// returns s, and any change of a method is one of the type.
//
// It also leaves out abi.TFlagRegularMemory. Go 1.28 can set the flags before it
// knows that one, so a type without methods that its package does not use lacks
// it. The function that compares two values, which the descriptor has too, says
// the same.
func withoutMethods(s *obj.ObjSymbol) *obj.ObjSymbol {
	const uncommon, method = 16, 16 // the sizes of the two
	const tflag, regularMemory = 20, 1 << 3
	for _, r := range s.Reloc {
		// Other references to the package are pointers.
		if !strings.HasPrefix(r.SymName, importpath) || r.Size != 4 || r.Offset+uncommon > len(s.Data) {
			continue
		}
		u := s.Data[r.Offset:]
		count, start := int(binary.LittleEndian.Uint16(u[4:])), r.Offset+int(binary.LittleEndian.Uint32(u[8:]))
		if start+count*method != len(s.Data) {
			break
		}
		t := *s
		t.Data = slices.Clone(s.Data[:start])
		clear(t.Data[r.Offset+4 : r.Offset+8]) // the numbers of methods and of exported ones
		t.Data[tflag] &^= regularMemory
		t.Reloc = slices.DeleteFunc(slices.Clone(s.Reloc), func(r obj.Reloc) bool { return r.Offset >= start })
		return &t
	}
	return s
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

	o      *obj.Dynamic
	places map[int]string // if this is the reflect package: which method is where in the descriptor of its Type
}

// Lookups are the ways in which functions find methods that take all packages
// of a program to tell apart.
type Lookups struct {
	// ByValue are the functions that look methods up with
	// reflect.Value.MethodByName, and in no other way.
	ByValue map[string]bool
	// Lists are the functions of each package that range over the methods of a
	// type (reflect.Type.Methods), which the compiler does not mark.
	Lists map[*Dynamic][]string
}

// LookupsIn finds them.
func LookupsIn(pkgs []*Dynamic) Lookups {
	places := map[int]string{}
	wrappers := map[string]bool{}
	for _, d := range pkgs {
		maps.Copy(places, d.places)
		for _, f := range d.o.Wrappers {
			wrappers[f] = true
		}
	}
	l := Lookups{ByValue: map[string]bool{}, Lists: map[*Dynamic][]string{}}
	for _, d := range pkgs {
		for f, uses := range d.o.ByValue {
			l.ByValue[f] = !slices.ContainsFunc(uses, func(at int) bool {
				name, ok := places[at]
				return !ok || strings.HasPrefix(name, "Method")
			})
		}
	}
	// calls returns what a package has that calls one of reflect's two, or one
	// of these wrappers. A wrapper alone does nothing: it is there for types
	// that embed one of reflect's.
	calls := func(d *Dynamic, wrappers map[string]bool) []string {
		var all []string
		for at, funcs := range d.o.OfType {
			if places[at] == "Methods" {
				all = append(all, funcs...)
			}
		}
		for f, funcs := range d.o.Lists {
			if f == "reflect.Value.Methods" || wrappers[f] {
				all = append(all, funcs...)
			}
		}
		slices.Sort(all)
		return slices.Compact(all)
	}
	lists := map[string]bool{}
	for _, d := range pkgs {
		for _, f := range calls(d, nil) {
			lists[f] = wrappers[f]
		}
	}
	for _, d := range pkgs {
		if all := slices.DeleteFunc(calls(d, lists), func(f string) bool { return wrappers[f] }); len(all) > 0 {
			l.Lists[d] = all
		}
	}
	return l
}

// ReadDynamic reads that from the package's object or archive.
func ReadDynamic(file string) (*Dynamic, error) {
	o, err := obj.ReadDynamic(file)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", file, err)
	}
	d := &Dynamic{Interfaces: map[string]Methods{}, ByName: o.ByName, Named: o.Named, Refers: o.Refers, o: o}
	for name, s := range o.Interfaces {
		if m := methods(s, o.Names); len(m) > 0 {
			d.Interfaces[strings.TrimPrefix(name, "type:")] = m
		}
	}
	if s := o.Interfaces["type:reflect.Type"]; s != nil {
		d.places = map[int]string{}
		for _, r := range s.Reloc {
			if n := o.Names[r.SymName]; n != nil && r.Offset > interfaceMethods {
				d.places[r.Offset] = methodName(n, "reflect")
			}
		}
	}
	o.Interfaces, o.Names = nil, nil // they hold on to the whole object
	return d, nil
}

package diff

import (
	"bytes"
	"encoding/binary"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// This file is for hgo's -struct-fields. An edit of a struct type changes its
// descriptor, and those of the types that have one in them: a struct with a
// field of the type, an array of it, a map with it. All of them are Layouts.
//
// The code that uses the new layout can take over as long as nothing with the
// old one is left. Most of that only the process can tell (agent/layouts.go).
// StructUses finds what the source tells.

// Layout is a type whose descriptor differs between the two objects.
type Layout struct {
	Name string // the symbol
	// Relaid is whether values are laid out in another way, or mean something
	// else. Otherwise only the tags of fields changed, or names.
	Relaid bool
	size   uint64 // of the old one
}

// Relayout is what a patch does to types, in all of its packages.
type Relayout struct {
	Types []Layout
	// Fit are types that have a relaid one in them, but are as they were.
	Fit []Layout
	// Shapes are types that generic code had for what it is instantiated with:
	// the compiler names them after the fields. Values that such code makes,
	// and variables that a closure or a pointer refers to, have such a type on
	// the heap. They are those that are gone, and those that stay because
	// another type has the same fields as a relaid one had.
	Shapes []string
	// Generics are the generic types whose declaration changed, by symbol name
	// without the "type:". Their instances are among the other types if both
	// objects of a package have them. The agent looks for more.
	Generics []string
	// Refused are instances of them that can't be patched.
	Refused []string
}

// Instance reports whether the type name, a symbol name without the "type:", is
// an instance of one of r.Generics.
func (r *Relayout) Instance(name string) bool {
	of, _, ok := strings.Cut(name, "[")
	return ok && slices.Contains(r.Generics, of)
}

// Compared are two compilations of a package.
type Compared struct{ Old, New, PkgPath string }

// Relayouts returns the types that differ in the packages. generics are as in
// Relayout.
func Relayouts(pkgs []Compared, generics []string) (*Relayout, error) {
	out := &Relayout{Generics: generics}
	same := map[string]uint64{} // instances of generics, with their sizes
	types := map[string]*obj.ObjSymbol{}
	shapes, was := map[string]bool{}, map[string]*obj.ObjSymbol{}
	for _, p := range pkgs {
		old, err := readSymbols(p.Old, p.PkgPath)
		if err != nil {
			return nil, err
		}
		now, err := readSymbols(p.New, p.PkgPath)
		if err != nil {
			return nil, err
		}
		out.Types = append(out.Types, layouts(old, now)...)
		for name, s := range now {
			if strings.HasPrefix(name, "type:") {
				types[name] = s
			}
		}
		for name, s := range old {
			if !strings.HasPrefix(name, "type:") {
				continue
			}
			was[name] = s
			if out.Instance(strings.TrimPrefix(name, "type:")) && now[name] != nil {
				if same[name] = sizeOf(s); !patchable(name, s, now[name]) {
					out.Refused = append(out.Refused, strings.TrimPrefix(name, "type:"))
				}
			}
			if strings.Contains(name, "go.shape.") && now[name] == nil {
				switch kindOf(s) {
				case reflect.Struct, reflect.Array, reflect.Map:
					shapes[name] = true
				}
			}
		}
	}
	slices.SortFunc(out.Types, func(a, b Layout) int { return strings.Compare(a.Name, b.Name) })
	out.Types = slices.CompactFunc(out.Types, func(a, b Layout) bool { return a.Name == b.Name })
	out.Fit = fits(types, out.Types)
	var twins []Layout
	for name, s := range types {
		if strings.HasPrefix(name, "type:go.shape.") && slices.ContainsFunc(out.Types, func(l Layout) bool { return l.Relaid && sameFields(s, was[l.Name]) }) {
			twins = append(twins, Layout{Name: name, Relaid: true})
			shapes[name] = true
		}
	}
	for _, l := range fits(types, twins) {
		if strings.Contains(l.Name, "go.shape.") {
			shapes[l.Name] = true
		}
	}
	out.Shapes = slices.Sorted(maps.Keys(shapes))
	for _, l := range slices.Concat(out.Types, out.Fit) {
		delete(same, l.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(same)) {
		out.Fit = append(out.Fit, Layout{Name: name, size: same[name]})
	}
	slices.Sort(out.Refused)
	out.Refused = slices.Compact(out.Refused)
	return out, nil
}

// Relaid returns the names of the relaid types and those in Fit, with their old
// sizes, and those of the generic types. It takes nil.
func (r *Relayout) Relaid() map[string]uint64 {
	out := map[string]uint64{}
	if r != nil {
		for _, l := range slices.Concat(r.Types, r.Fit) {
			if l.Relaid {
				out[l.Name] = l.size
			}
		}
		for _, name := range r.Generics {
			out["type:"+name] = 0
		}
	}
	return out
}

// The descriptor of a type: internal/abi.Type, and what follows.
const (
	typeSize   = 48
	kindAt     = 23
	flagAt     = 20
	nameAt     = 40 // with ptrToThis, up to typeSize
	fieldsAt   = 56 // in that of a struct: a slice
	fieldSize  = 24 // of an entry: the name, the type and the offset
	pointerLen = 8
)

func kindOf(s *obj.ObjSymbol) reflect.Kind {
	if s == nil || len(s.Data) < typeSize {
		return reflect.Invalid
	}
	return reflect.Kind(s.Data[kindAt] & 31)
}

func sizeOf(s *obj.ObjSymbol) uint64 { return binary.LittleEndian.Uint64(s.Data) }

// layouts returns the types that both objects have, with a difference.
func layouts(old, now map[string]*obj.ObjSymbol) []Layout {
	var out []Layout
	for name, a := range old {
		b := now[name]
		if b == nil || !strings.HasPrefix(name, "type:") || strings.HasPrefix(name, "type:.") {
			continue
		}
		switch k := kindOf(a); {
		case k != kindOf(b), k != reflect.Struct && k != reflect.Array && k != reflect.Map:
			continue
		}
		da, ra := layoutOf(a)
		db, rb := layoutOf(b)
		same := func(r, s obj.Reloc) bool { return r.Offset == s.Offset && r.SymName == s.SymName && r.Add == s.Add }
		if !bytes.Equal(da, db) || !slices.EqualFunc(ra, rb, same) {
			out = append(out, Layout{name, relaid(a, b, old, now), sizeOf(a)})
		}
	}
	slices.SortFunc(out, func(a, b Layout) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// sameFields reports whether two struct types have the same fields, whatever
// their tags are.
func sameFields(a, b *obj.ObjSymbol) bool {
	if kindOf(a) != reflect.Struct || kindOf(b) != reflect.Struct || sizeOf(a) != sizeOf(b) {
		return false
	}
	da, ra := layoutOf(a)
	db, rb := layoutOf(b)
	const from = fieldsAt + 3*pointerLen // the entries
	if len(da) != len(db) || len(da) < from || !bytes.Equal(da[from:], db[from:]) {
		return false
	}
	types := func(relocs []obj.Reloc) (out []string) {
		for _, r := range relocs {
			if r.Offset >= from && strings.HasPrefix(r.SymName, "type:") && !strings.HasPrefix(r.SymName, "type:.") {
				out = append(out, r.SymName)
			}
		}
		return out
	}
	return slices.Equal(types(ra), types(rb))
}

// layoutOf returns what counts in the descriptor s: not the methods, nor
// whether there is a pointer type.
func layoutOf(s *obj.ObjSymbol) ([]byte, []obj.Reloc) {
	s = withoutMethods(s)
	data := slices.Clone(s.Data)
	clear(data[nameAt:typeSize])
	relocs := slices.DeleteFunc(slices.Clone(s.Reloc), func(r obj.Reloc) bool { return r.Size != pointerLen })
	slices.SortFunc(relocs, func(a, b obj.Reloc) int { return a.Offset - b.Offset })
	return data, relocs
}

// fits returns the types in now that have one of the relaid types in them and
// did not change themselves.
func fits(now map[string]*obj.ObjSymbol, types []Layout) []Layout {
	known, in := map[string]bool{}, map[string]bool{}
	for _, l := range types {
		known[l.Name], in[l.Name] = true, l.Relaid
	}
	var out []Layout
	for more := true; more; {
		more = false
		for name, s := range now {
			if known[name] || !strings.HasPrefix(name, "type:") || strings.HasPrefix(name, "type:.") {
				continue
			}
			switch kindOf(s) {
			case reflect.Struct, reflect.Array, reflect.Map:
			default:
				continue
			}
			if _, relocs := layoutOf(s); slices.ContainsFunc(relocs, func(r obj.Reloc) bool { return in[r.SymName] }) {
				known[name], in[name], more = true, true, true
				out = append(out, Layout{name, true, sizeOf(s)})
			}
		}
	}
	slices.SortFunc(out, func(a, b Layout) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// relaid compares two descriptors of a type.
func relaid(a, b *obj.ObjSymbol, old, now map[string]*obj.ObjSymbol) bool {
	da, ra := layoutOf(a)
	db, rb := layoutOf(b)
	// Whether values can be compared as memory may differ with a name: _.
	if da[flagAt] = db[flagAt]; !bytes.Equal(da, db) || len(ra) != len(rb) {
		return true
	}
	was, is := map[int]string{}, map[int]string{}
	for i, r := range ra {
		s := rb[i]
		if r.Offset != s.Offset || r.Add != s.Add {
			return true
		}
		if strings.HasPrefix(r.SymName, namedata) && strings.HasPrefix(s.SymName, namedata) && kindOf(a) == reflect.Struct {
			was[r.Offset], is[r.Offset] = fieldName(old[r.SymName]), fieldName(now[s.SymName])
			if was[r.Offset] == "" || is[r.Offset] == "" {
				return true
			}
		} else if r.SymName != s.SymName {
			return true
		}
	}
	// A name that moved to another field is another matter than one that is new.
	has := func(names map[int]string, name string) bool {
		for _, n := range names {
			if n == name {
				return true
			}
		}
		return false
	}
	for at, name := range was {
		if name != is[at] && (has(is, name) || has(was, is[at])) {
			return true
		}
	}
	return false
}

// fieldName returns the name in a symbol laid out as internal/abi.Name.
func fieldName(s *obj.ObjSymbol) string {
	if s == nil || len(s.Data) == 0 {
		return ""
	}
	n, size := binary.Uvarint(s.Data[1:])
	if size <= 0 || 1+size+int(n) > len(s.Data) {
		return ""
	}
	return string(s.Data[1+size:][:n])
}

// patchable reports whether the type symbol name, one of the package's own that
// changed, can be patched as far as that depends on the type.
func patchable(name string, a, b *obj.ObjSymbol) bool {
	if a == nil || b == nil || strings.Contains(name, "·") || kindOf(a) != kindOf(b) || outgrown(a, b) {
		return false
	}
	switch kindOf(a) {
	case reflect.Struct:
		return true
	case reflect.Array, reflect.Map:
		// Only for what is in it. An array of another length, or a map of
		// other types, would leave values that don't have a type that changed.
		names := func(s *obj.ObjSymbol) (out []string) {
			_, relocs := layoutOf(s)
			for _, r := range relocs {
				if strings.HasPrefix(r.SymName, "type:") && !strings.HasPrefix(r.SymName, "type:.") {
					out = append(out, r.SymName)
				}
			}
			return out
		}
		lenAt := typeSize + 2*pointerLen // of internal/abi.ArrayType
		return slices.Equal(names(a), names(b)) && (kindOf(a) == reflect.Map || bytes.Equal(a.Data[lenAt:][:pointerLen], b.Data[lenAt:][:pointerLen]))
	}
	return false
}

// boxed returns the functions that may put a value of one of the types into an
// interface without making a copy on the heap: the compiler does that with a
// constant one. It is then in the program's read-only data, and looks like any
// other.
func boxed(syms map[string]*obj.ObjSymbol, local string, types map[string]uint64) []string {
	var out []string
	for name, s := range syms {
		if !symkind.IsText(s.Kind) {
			continue
		}
		sizes := map[uint64]bool{}
		for _, r := range s.Reloc {
			if size, ok := types[r.SymName]; ok && r.Type == reloctype.R_USEIFACE {
				sizes[size] = true
			}
		}
		if len(sizes) > 0 && slices.ContainsFunc(s.Reloc, func(r obj.Reloc) bool {
			t := syms[r.SymName]
			return t != nil && strings.HasPrefix(r.SymName, local) && !symkind.IsText(t.Kind) && sizes[uint64(t.Size)]
		}) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// boxedTypes returns the types of which the functions may have put a constant
// value into an interface, which is then as boxed says.
func boxedTypes(syms map[string]*obj.ObjSymbol, local string, funcs []string) []string {
	out := map[string]bool{}
	for _, name := range funcs {
		s := syms[name]
		if s == nil {
			continue
		}
		sizes := map[uint64]bool{}
		for _, r := range s.Reloc {
			if t := syms[r.SymName]; t != nil && strings.HasPrefix(r.SymName, local) && !symkind.IsText(t.Kind) {
				sizes[uint64(t.Size)] = true
			}
		}
		for _, r := range s.Reloc {
			// The size of a type of another package is not known here.
			if t := syms[r.SymName]; r.Type == reloctype.R_USEIFACE && len(sizes) > 0 && (t == nil || sizes[sizeOf(t)]) {
				out[r.SymName] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// funcValues returns the functions of the old code that are gone and that it
// used as values: something may still call them.
func funcValues(old, now map[string]*obj.ObjSymbol, tree closureTree) []string {
	gone := map[string]bool{}
	for _, s := range old {
		for _, r := range s.Reloc {
			f, ok := strings.CutSuffix(r.SymName, "·f")
			if ok && old[f] != nil && now[f] == nil && tree.root(f) == f {
				gone[f] = true
			}
		}
	}
	var out []string
	for f := range gone {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// zeros is how large the zero value is that the runtime and reflect have for
// all types (runtime.zeroVal). An interface can point to it.
const zeros = 1024

// structs completes r for hgo's -struct-fields.
func (r *Result) structs(types *Relayout) {
	for name, fp := range r.old.fp {
		now, moved := r.pairs[name]
		if !moved {
			now = name
		}
		if was, ok := r.new.fp[now]; !ok || was != fp {
			r.Outdated = append(r.Outdated, name)
		}
	}
	if r.OnlyInit {
		// New variables change what sets all of them. The code for the others
		// is the same, or NewInits finds that it is not.
		r.Outdated = slices.DeleteFunc(r.Outdated, func(name string) bool { return name == r.prefix+".init" })
	}
	r.Outdated = append(r.Outdated, r.Wrappers...)
	slices.Sort(r.Outdated)
	r.Constants = boxedTypes(r.old.syms, r.prefix+"..", r.Outdated)
	if relaid := types.Relaid(); len(relaid) > 0 {
		r.Boxed = boxed(r.old.syms, r.prefix+"..", relaid)
		r.FuncValues = funcValues(r.old.syms, r.new.syms, r.old.tree)
	}
}

// outgrown reports whether type a may have values in runtime.zeroVal, while
// those of b are too large for it.
func outgrown(a, b *obj.ObjSymbol) bool { return sizeOf(a) <= zeros && sizeOf(b) > zeros }

// Using returns the functions of the old code that uses finds: they can have a
// value of a changed type.
func (r *Result) Using(uses *StructUses) []string {
	var out []string
	for name := range r.old.fp {
		if r.uses(name, uses) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (r *Result) uses(name string, uses *StructUses) bool {
	use, known := uses.At[position(r.old.syms[name])]
	if use || known {
		return use
	}
	// The body of a loop over a function, or what a go or defer statement
	// calls: in the source it belongs to the function around it.
	p, ok := r.old.tree.parent[name]
	return ok && r.uses(p, uses) || !ok && !isInit(name, r.prefix)
}

// Resizes returns those of the names in r.Resized whose signature has a changed
// type in it. changed are those types, by symbol name without the "type:". All
// that calls such a function knows the type, and so does what calls an instance
// of a generic function for it.
func (r *Result) Resizes(uses *StructUses, changed map[string]bool) (known, other []string) {
	for _, name := range r.Resized {
		if instanceFor(name, changed) || methodOf(name, changed) || uses.Signatures[position(r.old.syms[name])] || uses.Signatures[position(r.new.syms[name])] {
			known = append(known, name)
		} else {
			other = append(other, name)
		}
	}
	return known, other
}

// methodOf reports whether the function is a method of one of the types that
// takes the value itself.
func methodOf(name string, types map[string]bool) bool {
	of, _, _ := strings.Cut(name, "[")
	if types[of] {
		return true // of a generic one
	}
	i := strings.LastIndex(name, ".")
	return i > 0 && types[name[:i]]
}

// instanceFor reports whether one of the types is a type argument in the name of
// a function, or in one.
func instanceFor(name string, types map[string]bool) bool {
	i := strings.Index(name, "[")
	if i < 0 {
		return false
	}
	for t := range types {
		for rest := name[i:]; ; {
			j := strings.Index(rest, t)
			if j < 0 {
				break
			}
			before, after := rest[j-1], rest[j+len(t):]
			if strings.IndexByte("[]*, (", before) >= 0 && (after == "" || strings.IndexByte("[],) ;", after[0]) >= 0) {
				return true
			}
			rest = after
			if rest == "" {
				break
			}
			rest = "." + rest
		}
	}
	return false
}

// Declared returns the types in r.Layouts that the source of the package names.
func (r *Result) Declared() []string {
	var out []string
	for _, l := range r.Layouts {
		if name := strings.TrimPrefix(l.Name, "type:"); strings.HasPrefix(name, r.prefix+".") {
			out = append(out, name)
		}
	}
	return out
}

// StartsWith returns those of the packages of rs whose initialization can get
// to one of the functions in funcs.
func StartsWith(rs []*Result, funcs map[string]bool) []string {
	syms := func(name string) *obj.ObjSymbol {
		for _, r := range rs {
			if s := r.old.syms[name]; s != nil {
				return s
			}
		}
		return nil
	}
	var out []string
	for _, r := range rs {
		seen := map[string]bool{}
		var visit func(name string) bool
		visit = func(name string) bool {
			name = strings.TrimSuffix(name, "·f")
			if seen[name] {
				return false
			}
			seen[name] = true
			if funcs[name] {
				return true
			}
			s := syms(name)
			return s != nil && slices.ContainsFunc(s.Reloc, func(r obj.Reloc) bool { return visit(r.SymName) })
		}
		for name := range r.old.fp {
			if isInit(name, r.prefix) && visit(name) {
				out = append(out, r.prefix)
				break
			}
		}
	}
	return out
}

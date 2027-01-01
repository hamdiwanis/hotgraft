// Package diff compares two compilations of the same package and reports
// which functions changed, so they can be patched without naming them.
package diff

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"hash"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/goloader/link"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// Object is one compilation of a package.
type Object struct {
	File string
	// Captures returns what its closures capture (Report), nil if
	// that is unknown. It is called only if closures may have changed.
	Captures func() Captures
	Leaks    func() Leaks // where its parameters go (Report), nil if that is unknown
	// Export returns the export data of a package that it was compiled with
	// (build.ExportData). It is for the new object, and only called if old code
	// calls a generic function that changed; nil if there is none.
	Export   func(pkgPath string) ([]byte, error)
	Gone     Gone      // for the old object: what the process has besides it
	Remains  Remains   // for the old object: what code older than it calls
	Replaced *Replaced // for the new one: what Replace returned, if signatures changed
	Structs  *Relayout // for the new one: how struct types change, if they may; nil otherwise
	// Embeds are, for the new one, the variables that have the same //go:embed
	// lines in both (Embedding). If SetEmbeds is set, their files may change (Result.Embeds).
	Embeds    map[string]bool
	SetEmbeds bool
}

func (o Object) leaks() Leaks {
	if o.Leaks == nil {
		return Leaks{}
	}
	return o.Leaks()
}

// Gone describes, by symbol, what earlier compilations declared and later ones
// did not. The process still has it: a declaration that comes back under the
// same name meets the old function, variable or type there.
type Gone map[string]Decl

// Decl is what has to stay the same about a declaration for the running code
// and new code to share it.
type Decl struct {
	Kind    string // "func", "var", "type", "dict" or "methods" (a type of which only those count)
	Layout  string `json:",omitempty"` // a variable's type and size
	Content string `json:",omitempty"` // hash of the initial value, the type without its methods, the dictionary or the code
	// Methods and Code are the methods of a type and their functions.
	Methods Methods              `json:",omitempty"`
	Code    map[string][2]string `json:",omitempty"`
}

func (d *Decl) methods(s *obj.ObjSymbol, syms map[string]*obj.ObjSymbol) {
	if m := methods(s, syms); len(m) > 0 {
		d.Methods, d.Code = m, methodCode(s, syms)
	}
}

// declOf describes the symbol name, if it is one of those kinds.
func declOf(x *hasher, prefix, name string) (Decl, bool) {
	s, ok := x.syms[name]
	if !ok || funcData(x.syms, name) {
		return Decl{}, false
	}
	d := Decl{}
	switch {
	case symkind.IsText(s.Kind):
		return Decl{Kind: "func"}, true
	case isDict(name):
		d.Kind = "dict"
	case strings.HasPrefix(name, "type:"+prefix+"."):
		// The hash covers what the descriptor points to as well: swapping two
		// fields of the same type, or changing a field from *A to *B, leaves
		// its bytes alone and changes only its relocations. Not the methods:
		// methodSets compares those.
		d.Kind = "type"
		d.methods(s, x.syms)
		s = withoutMethods(s)
	case hasMethodSet(name) && !s.IsInterface():
		d.Kind = "methods"
		d.methods(s, x.syms)
		return d, true
	case isGlobal(name, prefix):
		d.Kind, d.Layout = "var", fmt.Sprintf("%s %d", s.Type, s.Size)
	default:
		return Decl{}, false
	}
	d.Content = fmt.Sprintf("%x", x.symbol(s))
	return d, true
}

// sameLayout compares the layouts of a variable. An object can lack the name of
// its type if that is of another package (see obj.UnnamedType).
func sameLayout(old, now string) bool {
	i, j := strings.LastIndexByte(old, ' '), strings.LastIndexByte(now, ' ')
	if old == now || i < 0 || j < 0 || old[i:] != now[j:] {
		return old == now
	}
	oldPkg, oldID, noOld := obj.UnnamedType(old[:i])
	nowPkg, nowID, noNow := obj.UnnamedType(now[:j])
	in := func(typ, pkg string) bool {
		return strings.HasPrefix("type:"+strings.TrimLeft(strings.TrimPrefix(typ, "type:"), "*"), pkg)
	}
	switch {
	case noOld && noNow:
		// The number tells types apart only if the package is still the same.
		_, oldPrint, _ := strings.Cut(oldID, "@")
		_, nowPrint, _ := strings.Cut(nowID, "@")
		return oldPkg == nowPkg && oldPrint != nowPrint
	case noOld:
		return in(now, oldPkg)
	case noNow:
		return in(old, nowPkg)
	}
	return false
}

// Result lists what changed between the old and new object.
type Result struct {
	Changed  []string // existing functions whose body changed: patch these
	Added    []string // new functions; loaded automatically if a changed function uses them
	Warnings []string // changes hotgraft cannot apply (types, globals)
	Values   []Value  // variables whose initial value changed: set these
	InInit   []string // those among them that PKG.init uses, or sets in part
	// Embeds are the variables whose embedded files changed, if Object.SetEmbeds is
	// set. Otherwise there are warnings about them, which EmbedWarnings has.
	Embeds        []EmbedVar
	EmbedWarnings []string
	// NewVars are the new variables that the package's init sets. Each has a
	// warning. If OnlyInit is set, there are no others, but maybe one that
	// PKG.init changed: then the program may be able to do without a restart
	// (NewInits).
	NewVars  []string
	OnlyInit bool
	OtherNew []string // the other new variables, which the compiler laid out
	// Closures tells where the closures of the old code went, for those that
	// did not keep their name: to another number, or nowhere (""), when no
	// closure of the new code can take over from one that already exists.
	Closures map[string]string
	// Wrappers are the existing methods that the compiler makes, for a type that
	// gets them from an embedded field or from the type it points to, and whose
	// code changed: patch these too.
	Wrappers []string
	// Methods has the types whose method set changed, by name.
	Methods map[string]MethodSets
	// Kept are the functions with such closures that can outlive the call
	// that made them: those keep their old code.
	Kept []string
	// KeptFixed are those among them with such a closure that captures nothing:
	// it is not on the heap, but where the linker put it.
	KeptFixed []string
	// Gone and Remains are for the next comparison, when the new object is the
	// old one.
	Gone    Gone
	Remains Remains
	// Past is what the replaced code refers to, for later calls of Replace.
	Past *Past
	// Inside has the functions in Changed whose own code is as it was, with the
	// closures in them that changed. Those that exist run the new code already.
	Inside map[string][]string
	// Leave are the functions of the old code that call one that is replaced
	// by another (Object.Replaced), with what that one is there for: no
	// goroutine may be left in their old code. Refused is why that would not
	// be enough.
	Leave   map[string]string
	Refused []Refusal
	// Behind are the variables, of any package, that code refers to which stays
	// in the process and can still run, but has no counterpart in the new
	// object.
	Behind []string

	// These are only set if Object.Structs is. Layouts are the types of the
	// package that changed, without a warning if they can be patched. Outdated
	// are the functions of the old code that changed or are gone: if a type is
	// relaid, no goroutine may be in one. Resized are the functions that take
	// other arguments, or return them, for which there is no warning either.
	// Boxed may have put a value of a type where it can't be found, and
	// FuncValues are functions that are gone but may still be called. Constants
	// are the types for which the same as with Boxed goes for the code in
	// Outdated, for a later comparison.
	Layouts    []Layout
	Outdated   []string
	Resized    []string
	Boxed      []string
	FuncValues []string
	Constants  []string

	prefix             string // of the package's symbols
	old, new           *side
	oldLeaks, newLeaks func() Leaks
	export             func(pkgPath string) ([]byte, error)
	pairs              map[string]string // all of matchClosures
	replaced           Remains           // the old code that the patch replaces
}

// Nothing reports whether there is nothing to patch.
func (r *Result) Nothing() bool {
	return r.NoCode() && len(r.Embeds) == 0
}

// NoCode is Nothing, but embedded files can have changed.
func (r *Result) NoCode() bool {
	return len(r.Changed)+len(r.Wrappers)+len(r.Closures)+len(r.Values)+len(r.Layouts) == 0
}

// Objects compares two objects of package pkgPath ("main" for a main package).
func Objects(oldObj, newObj Object, pkgPath string) (*Result, error) {
	oldSyms, err := readSymbols(oldObj.File, pkgPath)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", oldObj.File, err)
	}
	newSyms, err := readSymbols(newObj.File, pkgPath)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", newObj.File, err)
	}
	// Symbol names spell the package path with some characters escaped (a
	// dot in its last element, for one).
	prefix := obj.PathToPrefix(pkgPath)
	oldHash, newHash := newHasher(oldSyms, prefix), newHasher(newSyms, prefix)
	replaced := newObj.Replaced
	newHash.replaced = replaced // so that whoever calls one has changed
	relaid := newObj.Structs.Relaid()
	var types []Layout
	if newObj.Structs != nil {
		oldHash.structs, newHash.structs = true, true
		types, newHash.layouts = layouts(oldSyms, newSyms), relaid
	}
	oldFP := fingerprints(oldHash, prefix)
	newFP := fingerprints(newHash, prefix)
	o := &side{oldSyms, oldFP, oldObj.Captures, closures(oldFP, prefix)}
	n := &side{newSyms, newFP, newObj.Captures, closures(newFP, prefix)}

	// before describes what the process has under a name.
	before := func(name string) (Decl, bool) {
		if d, ok := declOf(oldHash, prefix, name); ok {
			return d, true
		}
		d, ok := oldObj.Gone[name]
		return d, ok
	}

	changed := map[string]bool{}
	res := &Result{Closures: map[string]string{}, Gone: Gone{}, prefix: prefix, old: o, new: n, oldLeaks: oldObj.leaks, newLeaks: newObj.leaks, export: newObj.Export, Layouts: types}
	for name, d := range oldObj.Gone {
		if _, ok := newSyms[name]; !ok {
			if replaced.has(name) {
				d.Content = "" // it calls what is no longer there
			}
			res.Gone[name] = d
		}
	}
	for name := range oldSyms {
		if _, ok := newSyms[name]; ok {
			continue
		}
		d, ok := declOf(oldHash, prefix, name)
		if !ok {
			continue
		}
		if d.Kind == "func" {
			// Not closures: Closures says what becomes of those.
			switch _, own := oldFP[name]; {
			case own && o.tree.root(name) != name, !own && !isWrapper(name, prefix):
				continue
			case replaced.has(name):
			case own:
				d.Content = o.code(name)
			default:
				d.Content = fmt.Sprintf("%x", oldHash.symbol(oldSyms[name]))
			}
		}
		res.Gone[name] = d
	}
	// Initialization runs once, at startup: a patch cannot run it again.
	// Closures it creates (var h = func() {...}) are patched like others.
	ofVars := 0 // warnings about the initial values of variables
	for name := range union(oldFP, newFP) {
		if isInit(name, prefix) && oldFP[name] != newFP[name] && !(empty(oldSyms[name]) && empty(newSyms[name])) {
			res.Warnings = append(res.Warnings, "initialization changed (it only runs at startup): "+name)
			if !strings.HasPrefix(name, prefix+".init.") {
				ofVars++
			}
		}
	}
	for name, fp := range newFP {
		if replaced.has(name) {
			changed[name] = true
			continue
		}
		root := n.tree.root(name)
		_, rootExists := newFP[root]
		if _, existed := oldFP[root]; !existed && rootExists {
			switch was, had := before(root); {
			case root != name || isInit(name, prefix):
			case had && was.Kind != "func":
				res.Warnings = append(res.Warnings, "variable became a function (not supported): "+name)
			case had:
				// It was removed and is back: the new code would call the
				// body it had.
				if was.Content == "" || was.Content != n.code(name) {
					changed[name] = true
				}
			case strings.HasPrefix(name, prefix+"."):
				res.Added = append(res.Added, name)
			}
			continue
		}
		if o.args(name) != n.args(name) && root == name {
			// The source of the signature is the same (Signatures compares
			// that), but not what it means.
			if len(relaid) > 0 {
				res.Resized = append(res.Resized, name)
			} else {
				res.Warnings = append(res.Warnings, "signature changed (a type or constant in it did): "+name)
			}
		}
		// A changed closure is patched with the function it belongs to, so
		// that function creates the new version from now on. But variables
		// do not get their initial values again: see below for the closures
		// in those. New ones come with the value they are in.
		if old, ok := oldFP[name]; rootExists && (!ok || old != fp) && !isInit(name, prefix) && root != prefix+".init" {
			changed[root] = true
		}
	}
	// A closure created before the patch keeps running its old code unless
	// it is redirected too. The closure of an init function (a handler
	// registered there) has no other way to change: init never runs again.
	kept := map[string]bool{}
	fixed := map[string]bool{} // function values that are referred to
	for _, s := range oldSyms {
		for _, r := range s.Reloc {
			if strings.HasSuffix(r.SymName, "·f") {
				fixed[r.SymName] = true
			}
		}
	}
	pairs := map[string]string{} // all of matchClosures
	for root := range o.tree.children {
		if _, ok := o.tree.parent[root]; ok {
			continue
		}
		if same(o, n, root, root) {
			continue
		}
		matchClosures(o, n, root, root, func(a, b string) {
			pairs[a] = b
			if a != b {
				res.Closures[a] = b
			}
			if b == "" {
				if o.captures().lasting(oldSyms[a]) {
					kept[root] = true
					if fixed[a+"·f"] {
						res.KeptFixed = append(res.KeptFixed, root)
					}
				}
			} else if !same(o, n, a, b) {
				// Its own code can be the same, and only the call of a defer
				// or go statement in it another one: the compiler makes a
				// function for that.
				changed[b] = true
			}
		})
	}
	for root, k := range kept {
		if k {
			res.Kept = append(res.Kept, root)
		}
	}
	slices.Sort(res.Kept)
	slices.Sort(res.KeptFixed)
	res.KeptFixed = slices.Compact(res.KeptFixed)
	replaced.leave(o, n, prefix, pairs, res, changed)
	res.Inside = inside(o, n, res.Closures, changed)
	for name, s := range newSyms {
		if _, own := newFP[name]; own || !symkind.IsText(s.Kind) || !isWrapper(name, prefix) && !(len(relaid) > 0 && comparison(name)) || replaced.has(name) {
			continue
		}
		code := newHash.symbol(s)
		if old := oldSyms[name]; old == nil {
			if was, had := oldObj.Gone[name]; !had || was.Content == fmt.Sprintf("%x", code) {
				continue
			}
		} else if oldHash.symbol(old) == code {
			continue
		}
		res.Wrappers = append(res.Wrappers, name)
	}
	slices.Sort(res.Wrappers)
	res.Past = past(o, n, pairs, res.Wrappers)
	res.Behind = replaced.behind(o, n, pairs)
	for name := range changed {
		res.Changed = append(res.Changed, name)
	}
	slices.Sort(res.Changed)
	slices.Sort(res.Added)

	res.Methods = methodSets(oldSyms, newSyms, oldObj.Gone)
	for typ, sets := range res.Methods {
		for name, t := range sets.Old {
			if elem, ok := strings.CutPrefix(typ, "*"); ok && res.Methods[elem].Old[name] != "" {
				continue // the pointer type has it from the type itself
			}
			if now, ok := sets.New[name]; ok && now != t && !replaced.method(typ, name) {
				res.Warnings = append(res.Warnings, "signature changed (a type or constant in it did): "+MethodSymbol(typ, name))
			}
		}
	}

	// Type descriptors and globals of this package that changed shape.
	for name := range newSyms {
		now, ok := declOf(newHash, prefix, name)
		if !ok || now.Kind == "func" {
			continue
		}
		old, ok := before(name)
		if !ok {
			// A new variable with a static or zero initial value is laid out
			// by the compiler and loads with the patch. One that the
			// package's init computes would stay zero, so it restarts.
			if now.Kind == "var" && computed(newSyms, prefix, name) {
				res.Warnings = append(res.Warnings, "new global set by init (hgo run can do it): "+name)
				res.NewVars = append(res.NewVars, name)
			} else if now.Kind == "var" {
				res.OtherNew = append(res.OtherNew, name)
			}
			continue
		}
		if of := newObj.embedded(name, prefix); of != "" && newObj.SetEmbeds && old.Kind == now.Kind && old.Content != now.Content && (name != of || sameLayout(old.Layout, now.Layout)) {
			if slices.ContainsFunc(res.Embeds, func(v EmbedVar) bool { return v.Name == of }) {
				continue
			}
			if v, ok := embedChange(oldSyms, newSyms, of); ok {
				res.Embeds = append(res.Embeds, v)
				continue
			}
		}
		switch {
		case old.Kind == now.Kind && old.Content == now.Content && sameLayout(old.Layout, now.Layout):
		case now.Kind == "dict":
			// Callers pass a generic function its dictionary. One that is
			// running, or that this package does not hold, still passes the
			// old one, which the new body would read past or misread.
			res.Warnings = append(res.Warnings, "generic function uses its type parameters differently (not supported): "+strings.Replace(name, "..dict.", ".", 1))
		case now.Kind == "type" && newObj.Structs != nil && patchable(name, oldSyms[name], newSyms[name]):
		case now.Kind == "type":
			res.Warnings = append(res.Warnings, "type changed (not supported): "+strings.TrimPrefix(name, "type:"))
		case old.Kind == "func":
			res.Warnings = append(res.Warnings, "function became a variable (not supported): "+name)
		case !sameLayout(old.Layout, now.Layout):
			res.Warnings = append(res.Warnings, "global changed type (not supported): "+name)
		default:
			file := newObj.embedded(name, prefix) != "" // the program hears of it, or restarts
			if v, ok := valueChange(oldHash, newHash, name); ok && !file {
				res.Values = append(res.Values, v)
				if init := prefix + ".init"; refersTo(oldSyms[init], name) || refersTo(newSyms[init], name) {
					res.InInit = append(res.InInit, name)
				}
				continue
			}
			// The running program holds the variable's current value; a new
			// initial value only takes effect from a fresh start.
			why := "initial value changed (it only applies at startup): " + name
			res.Warnings = append(res.Warnings, why)
			if file {
				res.EmbedWarnings = append(res.EmbedWarnings, why)
			}
		}
	}
	slices.Sort(res.Warnings)
	res.Warnings = slices.Compact(res.Warnings)
	res.pairs = pairs
	if newObj.Structs != nil {
		res.structs(newObj.Structs)
	}
	res.replaced = res.replaces()
	res.Remains = res.remains(oldObj.Remains, replaced)
	slices.Sort(res.InInit)
	slices.Sort(res.NewVars)
	slices.Sort(res.OtherNew)
	res.OnlyInit = len(res.NewVars) > 0 && len(res.Warnings) == len(res.NewVars)+ofVars
	slices.SortFunc(res.Values, func(a, b Value) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(res.Embeds, func(a, b EmbedVar) int { return strings.Compare(a.Name, b.Name) })
	return res, nil
}

// isGlobal reports whether name is a package-level variable of the package
// with symbol prefix prefix, not compiler-generated data.
func isGlobal(name, prefix string) bool {
	return strings.HasPrefix(name, prefix+".") && !strings.HasPrefix(name, prefix+"..") &&
		!strings.Contains(name, "·") && !strings.HasPrefix(name, "type:")
}

// isDict reports whether name is the dictionary of an instance of a generic
// function: the types, itabs and functions its body needs.
func isDict(name string) bool { return strings.Contains(name, "..dict.") }

// isInit reports whether name is the package's initialization function, one
// of its init() functions (pkg.init, pkg.init.0, ...), or the part of its
// initialization that fills a large map literal (pkg.map.init.0, ...), which
// the compiler puts in a function of its own.
func isInit(name, prefix string) bool {
	if n, ok := strings.CutPrefix(name, prefix+".map.init."); ok {
		return n != "" && strings.Trim(n, "0123456789") == ""
	}
	rest, ok := strings.CutPrefix(name, prefix+".init")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	n, ok := strings.CutPrefix(rest, ".")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

// empty reports whether a function is missing or only returns. The first
// variable with an initial value gives a package an init function, also when
// the compiler lays out the value and there is nothing to run.
func empty(s *obj.ObjSymbol) bool {
	if s == nil {
		return true
	}
	code := strings.TrimRight(string(s.Data), "\x00")
	return len(s.Reloc) == 0 && (code == "\xc3" || code == "\xc0\x03\x5f\xd6") // RET on amd64, arm64
}

func union(a, b map[string][32]byte) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// isWrapper reports whether name, a function that fingerprints leaves out, is a
// method the compiler makes that can change while its name stays: it calls
// that of an embedded field, and another one if the type gets a method of its
// own. Those that Go 1.28 shares between types (pkg..embed...) are named after
// what they call.
func isWrapper(name, prefix string) bool {
	return !strings.HasPrefix(name, "type:") && !strings.HasPrefix(name, prefix+"..")
}

// comparison reports whether name is a function that the compiler made to
// compare or hash the values of a type.
func comparison(name string) bool {
	return strings.HasPrefix(name, "type:.eq.") || strings.HasPrefix(name, "type:.hash.")
}

// funcData reports whether name is data the compiler attaches to a function
// (F.argliveinfo, F.stkobj, F.opendefer, F.arginfo1, ...): it changes with
// the function's body and is loaded with it.
func funcData(syms map[string]*obj.ObjSymbol, name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return false
	}
	f, ok := syms[name[:i]]
	return ok && symkind.IsText(f.Kind)
}

// fingerprints hashes the code and relocations of every function in the
// object that comes from the source of the package with symbol prefix prefix,
// and of every instance of a generic function, whatever package declares it:
// the compiler puts those in the packages that use them. References to the
// package's own compiler-generated data (pkg..stmp_N and friends) are hashed
// by content, because their numbering shifts whenever another function in the
// file changes.
func fingerprints(x *hasher, prefix string) map[string][32]byte {
	out := map[string][32]byte{}
	for name, s := range x.syms {
		// Other DupOK text is compiler-generated and identical in every
		// package that emits it.
		if !symkind.IsText(s.Kind) || strings.HasPrefix(name, x.local) || s.DupOK && !strings.Contains(name, "[") {
			continue
		}
		// A function with another package's prefix is a go:linkname that
		// gives it that symbol: its source is here all the same.
		out[name] = x.symbol(s)
	}
	return out
}

// hasher hashes the symbols of one object by their bytes and what they refer
// to. Names say what most references are, but data the compiler made
// (pkg..stmp_N, ...) is numbered per compilation, so that is followed
// instead: its bytes and, in turn, what it points to. A string literal is
// reached that way (code -> pkg..stmp_N -> string bytes), so editing it
// changes the hash even when the length stays the same.
type hasher struct {
	syms  map[string]*obj.ObjSymbol
	local string              // prefix of the package's compiler-made symbols
	data  map[string]*content // what was followed so far
	// replaced says which names stand for something else than in the code that
	// this is compared with.
	replaced *Replaced
	// structs is whether Object.Structs is set, and layouts has its relaid
	// types: the code that refers to one has changed.
	structs bool
	layouts map[string]uint64
}

// content is the hash of a symbol that is followed.
type content struct {
	sum  [32]byte
	done bool // false while what it refers to is being hashed
	loop bool // it refers to itself, or to something that does
}

func newHasher(syms map[string]*obj.ObjSymbol, prefix string) *hasher {
	return &hasher{syms: syms, local: prefix + "..", data: map[string]*content{}}
}

// symbol hashes s.
func (x *hasher) symbol(s *obj.ObjSymbol) (sum [32]byte) {
	h := sha256.New()
	x.write(h, s, func(name string) { x.of(name).write(h) })
	h.Sum(sum[:0])
	return sum
}

func (c *content) write(h hash.Hash) {
	h.Write([]byte("content:"))
	h.Write(c.sum[:])
}

// write writes s and the names of what it refers to, and calls follow for the
// references whose content counts.
func (x *hasher) write(h hash.Hash, s *obj.ObjSymbol, follow func(name string)) {
	var buf [24]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(len(s.Data)))
	h.Write(buf[:8])
	h.Write(s.Data)
	if x.structs && s.Func != nil {
		// Where the function has pointers: that can be all that changes.
		for _, name := range s.Func.FuncData {
			if strings.HasPrefix(name, "gclocals·") {
				h.Write([]byte(name))
			} else if d := x.syms[name]; d != nil && strings.HasSuffix(name, ".stkobj") {
				h.Write(d.Data)
				for _, r := range d.Reloc {
					h.Write([]byte(r.SymName))
				}
			}
		}
	}
	for _, r := range s.Reloc {
		binary.LittleEndian.PutUint64(buf[:], uint64(r.Offset))
		binary.LittleEndian.PutUint64(buf[8:], uint64(r.Type)<<32|uint64(r.Size))
		binary.LittleEndian.PutUint64(buf[16:], uint64(r.Add))
		h.Write(buf[:])
		if x.followed(r.SymName) {
			follow(r.SymName)
		} else {
			h.Write([]byte(r.SymName))
			if x.replaced.has(r.SymName) {
				h.Write([]byte{1})
			}
			if _, ok := x.layouts[r.SymName]; ok && s.Func != nil {
				h.Write([]byte{2})
			}
		}
		h.Write([]byte{0})
	}
}

// followed reports whether a reference to name stands for name's content: the
// compiler's own numbered data, and content-addressed symbols (go:string...).
func (x *hasher) followed(name string) bool {
	if !strings.HasPrefix(name, x.local) && !strings.HasPrefix(name, "go:") && name != "" {
		return false
	}
	// Dictionaries are named after their function and types, not numbered,
	// and compared on their own (Objects).
	t, ok := x.syms[name]
	return ok && !symkind.IsText(t.Kind) && !isDict(name)
}

// of returns the content of name, however deep that goes. Each symbol is
// hashed once, so that a large table costs the same if many functions use it.
func (x *hasher) of(name string) *content {
	c := x.visit(name)
	if c.loop && c.sum == [32]byte{} {
		c.sum = x.walk(name)
	}
	return c
}

// visit finds out whether name's content has a loop, and hashes it if not.
func (x *hasher) visit(name string) *content {
	if c, ok := x.data[name]; ok {
		return c
	}
	c := &content{}
	x.data[name] = c
	h := sha256.New()
	x.write(h, x.syms[name], func(name string) {
		// One not done is waiting for this one: a loop.
		t := x.visit(name)
		c.loop = c.loop || t.loop || !t.done
		t.write(h)
	})
	if !c.loop {
		h.Sum(c.sum[:0])
	}
	c.done = true
	return c
}

// walk hashes content that has loops: the symbols on them are numbered as they
// are met, starting from name, and written once.
func (x *hasher) walk(name string) (sum [32]byte) {
	h := sha256.New()
	met := map[string]int{}
	var follow func(name string)
	follow = func(name string) {
		if c := x.visit(name); !c.loop {
			c.write(h)
			return
		}
		n, again := met[name]
		if !again {
			n = len(met)
			met[name] = n
		}
		fmt.Fprintf(h, "loop:%d;", n)
		if !again {
			x.write(h, x.syms[name], follow)
		}
	}
	follow(name)
	h.Sum(sum[:0])
	return sum
}

// initWrites reports whether the package's init function (or a function it
// calls in the same package, such as an initializer's closure) refers to the
// variable name: then its initial value is computed at run time. prefix is
// the package's symbol prefix.
func initWrites(syms map[string]*obj.ObjSymbol, prefix, name string) bool {
	seen := map[string]bool{}
	var visit func(fn string) bool
	visit = func(fn string) bool {
		if seen[fn] {
			return false
		}
		seen[fn] = true
		s, ok := syms[fn]
		if !ok || !symkind.IsText(s.Kind) {
			return false
		}
		for _, r := range s.Reloc {
			if r.SymName == name {
				return true
			}
			if (strings.HasPrefix(r.SymName, prefix+".init") || isInit(r.SymName, prefix)) && visit(r.SymName) {
				return true
			}
		}
		return false
	}
	return visit(prefix + ".init")
}

// symCache keeps recently parsed objects by content: the new object of one
// save is the old object of the next, so each compilation is parsed once. It
// has at least the last one, which can be large, and more if they are smaller
// than cacheSize together.
var symCache struct {
	sync.Mutex
	objs []*parsed // the ones used last at the end
	size int64
}

// parsed is an object in symCache.
type parsed struct {
	key  string // the package and a hash of the file
	size int64  // of the file; the symbols take up to twice as much
	syms map[string]*obj.ObjSymbol
}

const cacheSize = 32 << 20

// cached returns the symbols of the object with the key, nil if symCache does
// not have it. add is put into the cache first, if it is not nil.
func cached(key string, add *parsed) map[string]*obj.ObjSymbol {
	c := &symCache
	c.Lock()
	defer c.Unlock()
	i := slices.IndexFunc(c.objs, func(p *parsed) bool { return p.key == key })
	switch {
	case i >= 0:
		p := c.objs[i]
		c.objs = append(slices.Delete(c.objs, i, i+1), p)
	case add != nil:
		c.objs = append(c.objs, add)
		c.size += add.size
		for c.size > cacheSize && len(c.objs) > 1 {
			c.size -= c.objs[0].size
			c.objs = slices.Delete(c.objs, 0, 1)
		}
	default:
		return nil
	}
	return c.objs[len(c.objs)-1].syms
}

func readSymbols(file, pkgPath string) (map[string]*obj.ObjSymbol, error) {
	return readSymbolsOnce(file, pkgPath, true)
}

// readSymbolsOnce is readSymbols. keep is false if nobody will need the object
// soon: then it leaves the cache to those that somebody does.
func readSymbolsOnce(file, pkgPath string, keep bool) (map[string]*obj.ObjSymbol, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return nil, err
	}
	key := pkgPath + "\x00" + string(h.Sum(nil))
	if s := cached(key, nil); s != nil {
		return s, nil
	}
	s, err := link.ReadObjSymbols(file, pkgPath)
	if err != nil || !keep {
		return s, err
	}
	return cached(key, &parsed{key, size, s}), nil
}

// Signatures returns the signature of every function and method declared in
// the Go files, keyed by name ("F", "T.M"), without parameter names. Code
// compiled against one signature cannot call a body built for another, so
// hgo restarts when one changes. It also returns what each type alias stands
// for ("type A"): wherever A is written, that is what is meant.
func Signatures(files []string) (map[string]string, error) {
	fset := token.NewFileSet()
	out := map[string]string{}
	var own map[string]bool // names that are not the language's in this function
	params := map[*ast.Object]int{}
	expr := func(e ast.Expr) string {
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if i, ok := params[id.Obj]; ok {
					id.Name = fmt.Sprint("$", i) // whatever it is called
				} else if builtinTypes[id.Name] != "" && !own[id.Name] {
					id.Name = builtinTypes[id.Name]
				}
			}
			return true
		})
		var sb strings.Builder
		_ = printer.Fprint(&sb, fset, e)
		return strings.ReplaceAll(sb.String(), "interface{}", builtinTypes["any"])
	}
	fields := func(l *ast.FieldList) string {
		if l == nil {
			return "()"
		}
		var parts []string
		for _, f := range l.List {
			for range max(1, len(f.Names)) {
				parts = append(parts, expr(f.Type))
			}
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	var parsed []*ast.File
	declared := map[string]bool{} // by the package itself
	for _, file := range files {
		af, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return nil, err
		}
		qualify(af)
		parsed = append(parsed, af)
		numberTypeParams(af, params)
		for _, d := range af.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					declared[sp.(*ast.TypeSpec).Name.Name] = true
				}
			}
		}
	}
	for _, af := range parsed {
		for _, d := range af.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					ts := sp.(*ast.TypeSpec)
					if !ts.Assign.IsValid() {
						continue
					}
					own = maps.Clone(declared)
					if ts.TypeParams != nil {
						for _, f := range ts.TypeParams.List {
							for _, n := range f.Names {
								own[n.Name] = true
							}
						}
					}
					out["type "+ts.Name.Name] = fields(ts.TypeParams) + " = " + expr(ts.Type)
				}
			}
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name == "init" || fd.Name.Name == "_" {
				continue
			}
			own = maps.Clone(declared)
			for _, n := range typeParams(fd) {
				own[n] = true
			}
			key, sig := fd.Name.Name, ""
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				recv := fd.Recv.List[0].Type
				sig = expr(recv) + " "
				base := recv
				for {
					switch t := base.(type) {
					case *ast.StarExpr:
						base = t.X
						continue
					case *ast.IndexExpr:
						base = t.X
						continue
					case *ast.IndexListExpr:
						base = t.X
						continue
					case *ast.ParenExpr:
						base = t.X
						continue
					}
					break
				}
				key = expr(base) + "." + key
			}
			sig += "func" + fields(fd.Type.TypeParams) + fields(fd.Type.Params) + fields(fd.Type.Results)
			out[key] = sig
		}
	}
	return out, nil
}

// builtinTypes are the language's types that have two names, with one spelling
// for both that no declared type can have.
var builtinTypes = map[string]string{
	"any":  "·any", // and interface{}
	"byte": "·uint8", "uint8": "·uint8",
	"rune": "·int32", "int32": "·int32",
}

// typeParams returns the names of a function's type parameters, or of those
// its receiver has.
func typeParams(fd *ast.FuncDecl) []string {
	var names []string
	add := func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			names = append(names, id.Name)
		}
		return true
	}
	if fd.Type.TypeParams != nil {
		for _, f := range fd.Type.TypeParams.List {
			for _, n := range f.Names {
				add(n)
			}
		}
	}
	if fd.Recv != nil && len(fd.Recv.List) == 1 {
		ast.Inspect(fd.Recv.List[0].Type, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.IndexExpr:
				ast.Inspect(n.Index, add)
			case *ast.IndexListExpr:
				for _, x := range n.Indices {
					ast.Inspect(x, add)
				}
			}
			return true
		})
	}
	return names
}

// SignatureChanges lists the functions whose signature differs between two
// results of Signatures, and the type aliases ("type A"). Added and removed
// ones are not listed.
func SignatureChanges(old, new map[string]string) []string {
	var out []string
	for name, sig := range new {
		if o, ok := old[name]; ok && o != sig {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// API hashes what code importing the package compiles against: constants
// (their values are copied into importers), types, the types of variables,
// function and method signatures, and the bodies of generic functions (each
// importer compiles its own instances). Ordinary function bodies are left
// out: with inlining off, importers only call them. Positions and comments
// are not part of it.
func API(files []string) (string, error) {
	fset := token.NewFileSet()
	h := sha256.New()
	print := func(n any) {
		_ = printer.Fprint(h, fset, n)
		h.Write([]byte{0})
	}
	for _, file := range files {
		af, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return "", err
		}
		qualify(af)
		for _, d := range af.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					continue
				}
				if d.Tok == token.VAR {
					for _, sp := range d.Specs {
						vs := sp.(*ast.ValueSpec)
						for _, n := range vs.Names {
							h.Write([]byte(n.Name + " "))
						}
						if vs.Type != nil {
							print(vs.Type)
						} else {
							// The type comes from the values: a literal's
							// kind or type is enough.
							for _, v := range vs.Values {
								switch v := v.(type) {
								case *ast.BasicLit:
									h.Write([]byte(v.Kind.String()))
								case *ast.CompositeLit:
									print(v.Type)
								default:
									print(v)
								}
							}
						}
					}
					continue
				}
				print(d)
			case *ast.FuncDecl:
				generic := d.Type.TypeParams != nil
				if d.Recv != nil && len(d.Recv.List) == 1 {
					t := d.Recv.List[0].Type
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					switch t.(type) {
					case *ast.IndexExpr, *ast.IndexListExpr:
						generic = true
					}
					print(d.Recv)
				}
				h.Write([]byte(d.Name.Name))
				print(d.Type)
				if generic && d.Body != nil {
					print(d.Body)
				}
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// refersTo reports whether s, which can be nil, refers to the symbol name.
func refersTo(s *obj.ObjSymbol, name string) bool {
	return s != nil && slices.ContainsFunc(s.Reloc, func(r obj.Reloc) bool { return r.SymName == name })
}

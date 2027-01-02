package diff

import (
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

// A variable can get a new computed value only if the old one is as its
// initialization left it, and nothing but the variable has it. For values that
// the compiler laid out the agent compares memory. Of others nobody knows what
// was in them, so the source has to tell: no code may assign to the variable or
// to something in it, have a pointer to it, or keep a copy that would go on
// with the old value. That is found by name, as Pointers has it, and by type.

// TypesIn type-checks the package in sources, without the functions' bodies.
// archives is as for ConstantsIn.
func TypesIn(sources map[string][]byte, pkgPath string, archives map[string]string) (pkg *types.Package, err error) {
	defer func() {
		if r := recover(); r != nil { // as in ConstantsIn
			err = fmt.Errorf("can't read the types of %s: %v", pkgPath, r)
		}
	}()
	fset := token.NewFileSet()
	var files []*ast.File
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		f, err := parser.ParseFile(fset, file, sources[file], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	conf := types.Config{
		Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			if archives[path] == "" {
				return nil, errors.New("no archive of " + path)
			}
			return openArchive(archives[path])
		}),
		Error:            func(error) {}, // the compiler has checked the package
		IgnoreFuncBodies: true,
		Sizes:            types.SizesFor("gc", runtime.GOARCH),
	}
	pkg, _ = conf.Check(pkgPath, fset, files, nil)
	if pkg == nil {
		return nil, errors.New("no types")
	}
	return pkg, nil
}

// What steady finds out about a variable.
const (
	mayHave = "the program may have changed it since"
	kept    = "other code has a copy of the old one"
	partly  = "other code may have a part of the old one"
	opaque  = "it can hold anything"
	started = "a goroutine was started with the old one"
)

// steady looks at a variable and its type.
type steady struct {
	uses Pointers
	// near is like uses, but only has the code that can use the variable by its
	// name. depth is how many fields deep steady is: others can use those.
	near  Pointers
	depth int
	own   func(path string) bool // whether the program's own code has the package
	// leaks is as Around.Leaks, and patched as Around.Patched.
	leaks   func(pkgPath string) Leaks
	patched map[string]bool
	// funcs is whether there is a function in the value. It may have state.
	funcs bool
	// errs is whether there is an error in it, but for the variable itself.
	errs bool
	// reads is set if it only matters that the variable is as it was. Others can
	// have a copy, but through a pointer they can also change what it points to.
	reads bool
	// made reports whether the value may have a pointer to a value of the type
	// that the initialization made. If not, it points to variables, which stay.
	// It can be nil.
	made func(t types.Type) bool
	// at is the field that the answer is about, if it is not the variable.
	at   string
	seen map[seen]bool
	// unseen reports whether the value may have a function that the search of the
	// memory does not find a copy of (holders.go): one that captured nothing. If
	// it is nil, it may.
	unseen func() bool
}

// place is where a part of the value is.
type place struct {
	// name is what the source calls it: that of a variable or a field. An element
	// has the name of what it is in.
	name string
	// elem is set for an element, also one of an element. Code can have a copy of
	// it under any name.
	elem bool
	// embedded is set for a field without a name of its own: code can use what is
	// in it, and call its methods, as if that was in the struct.
	embedded bool
	// shared is set if code can get to it under another name: there is a pointer to
	// it, or to what it is a part of. What is in a map or a slice is not shared
	// just for that. Who has the map or the slice has it under a name that counts
	// as a copy.
	shared bool
	// level is 1 for an element of what has the name, 2 for one of that, as in
	// going.
	level int
}

type seen struct {
	place
	typ types.Type
	top bool // the variable, whose name counts in less code
}

func (s *steady) has(how, name string) bool {
	if s.depth == 0 && s.near != nil {
		return s.near.has(how + name)
	}
	return s.uses.has(how + name)
}

// variable returns why the variable of that name and type may not be as it was,
// or may not be the only one that has its value, "" if it is.
func (s *steady) variable(name string, t types.Type) string {
	at := place{name: name}
	if s.has("&", name) {
		if _, ok := t.Underlying().(*types.Struct); !ok || !s.reads || s.has("<", name) {
			return mayHave
		}
		if _, ok := immutable[typeName(t)]; ok {
			return mayHave
		}
		at.shared = true
	}
	return s.part(at, t)
}

// keeps reports whether the variable with the symbol name, of a package that pkg
// is or imports, is known to be as the initialization of the package left it.
func (s *steady) keeps(pkg *types.Package, name string) bool {
	in, v := symbolPackage(name)
	p := findPackage(pkg, in)
	if p == nil {
		return false
	}
	o, ok := p.Scope().Lookup(v).(*types.Var)
	if !ok {
		return false
	}
	r := &steady{uses: s.uses, own: s.own, reads: true}
	if p == pkg {
		r.near = s.near // the others can be used elsewhere
	}
	return r.variable(v, o.Type()) == ""
}

// part looks at a part of the value, of type t, and at all that is in it. Every
// part goes through here, wherever it is: the variable itself, fields, elements
// and what a pointer leads to.
func (s *steady) part(at place, t types.Type) string {
	name := at.name
	key := seen{at, t, s.depth == 0}
	if s.seen[key] {
		return ""
	}
	if s.depth > 50 {
		return mayHave
	}
	if s.seen == nil {
		s.seen = map[seen]bool{}
	}
	s.seen[key] = true

	u := t.Underlying()
	_, pointer := u.(*types.Pointer)
	_, slice := u.(*types.Slice)
	_, isBasic := u.(*types.Basic)
	copied, elsewhere := kept, kept
	if at.elem {
		copied, elsewhere = partly, partly
	}

	// Could code have changed it?
	if s.depth > 0 && s.has("&", name) && (at.shared || slice) { // &x.list[i] in a copy x is in this list
		return mayHave
	}
	// A number in a struct that nothing points to is changed in a copy of that.
	// What holds the struct has a name that counts.
	if !at.elem && s.has("<", name) && (s.depth == 0 || at.shared || !isBasic) {
		return mayHave
	}
	if _, ok := u.(*types.Array); ok && s.has("[:]", name) {
		return mayHave
	}
	if pointer && (s.depth > 0 || at.elem) && s.made != nil && !s.made(u.(*types.Pointer).Elem()) {
		// It points to a variable, which stays. The memory of the program does not
		// tell who else has the address from here.
		if !s.reads && s.has("$", name) {
			return elsewhere
		}
		return ""
	}

	// Could code have copied it, or something that goes on with it?
	if !s.reads && !at.elem && s.has("%", name) {
		return started
	}
	if !s.reads && s.bound(t, func(m string) bool { return s.has("^", name+"."+m) || at.elem && s.uses.has("^"+m) }) {
		return copied
	}
	if k, ok := immutable[typeName(t)]; ok {
		for _, m := range k.changes {
			if s.has("", name+"."+m) || at.elem && s.uses.has("!"+m) {
				return mayHave
			}
		}
		if !s.reads && (pointer && !at.elem && s.has("@", name) || hidden(t, false) && s.has("$", name)) {
			return copied
		}
		return ""
	}
	why, shared := s.methods(at, t)
	if why != "" {
		return why
	}
	at.shared = at.shared || shared
	has := s.has("@", name)
	if at.elem {
		has = s.handed(at)
	}
	in := place{name: name, elem: true, shared: at.shared, level: min(at.level+1, levels)}

	switch u := u.(type) {
	case *types.Basic:
		if u.Kind() == types.UnsafePointer {
			return mayHave
		}
	case *types.Interface:
		if !isError(t) {
			return opaque
		}
		s.errs = s.errs || s.depth > 0 || at.elem
	case *types.Signature:
		s.funcs = true
		if !s.reads && (has && !at.elem || s.has("$", name) && s.static()) {
			return copied
		}
	case *types.Pointer:
		if has && !s.reads {
			return copied
		}
		if _, ok := u.Elem().Underlying().(*types.Struct); !ok {
			return mayHave // through the pointer
		}
		if at.elem && !s.reads && slices.ContainsFunc(methodsOf(t), func(f *types.Func) bool { return s.uses.has("!"+f.Name()) && s.leaves(f) }) {
			return copied
		}
		return s.fields(place{name: name, elem: at.elem, shared: true, level: at.level}, u.Elem())
	case *types.Map:
		if has {
			return copied
		}
		in.shared = false // nothing can point to one
		if (refers(u.Key().Underlying()) || hidden(u.Key(), true)) && s.has("~", name) {
			return partly
		}
		if why := s.part(in, u.Key()); why != "" {
			return why
		}
		return s.part(in, u.Elem())
	case *types.Slice:
		if has {
			return copied
		}
		return s.part(in, u.Elem())
	case *types.Array:
		if has && !at.elem && !s.flat(t) {
			return copied
		}
		return s.part(in, u.Elem())
	case *types.Struct:
		if has && !at.elem && !s.flat(t) {
			return copied
		}
		if !s.reads && s.has("$", name) && hidden(t, s.static()) {
			return copied
		}
		at.shared = at.shared || !at.elem && s.has("!", name)
		return s.fields(at, t)
	default:
		return mayHave
	}
	return ""
}

// handed reports whether code may keep the element at a place or change what it
// leads to, under another name.
func (s *steady) handed(at place) bool {
	for l := range at.level + 1 {
		if s.has(levelKey(l), at.name) {
			return true
		}
	}
	return false
}

func levelKey(level int) string { return "$" + strconv.Itoa(level) + " " }

// refers reports whether a copy of a value of type u leads to the same memory.
func refers(u types.Type) bool {
	switch u.(type) {
	case *types.Pointer, *types.Map, *types.Slice, *types.Chan:
		return true
	}
	return false
}

// hidden reports whether a copy of a value of type t can have something that the
// search of the memory does not find: what is in the program from the beginning
// and has a name, or never changes. funcs is whether there are such functions.
func hidden(t types.Type, funcs bool) bool {
	switch name := typeName(t); name {
	case "*time.Location", "reflect.Type", "crypto/elliptic.Curve", "crypto/mldsa.Parameters":
		return true
	case "time.Time":
		return false // like a number
	}
	switch u := t.Underlying().(type) {
	case *types.Signature:
		return funcs
	case *types.Array:
		return hidden(u.Elem(), funcs)
	case *types.Struct:
		for f := range u.Fields() {
			if hidden(f.Type(), funcs) {
				return true
			}
		}
	}
	return false
}

func (s *steady) static() bool { return s.unseen == nil || s.unseen() }

// findPackage returns the package with the symbol prefix, if it is pkg or one that
// pkg imports, directly or not.
func findPackage(pkg *types.Package, prefix string) *types.Package {
	seen := map[*types.Package]bool{}
	var find func(p *types.Package) *types.Package
	find = func(p *types.Package) *types.Package {
		if p == nil || seen[p] {
			return nil
		}
		seen[p] = true
		if obj.PathToPrefix(p.Path()) == prefix {
			return p
		}
		for _, q := range p.Imports() {
			if r := find(q); r != nil {
				return r
			}
		}
		return nil
	}
	return find(pkg)
}

// methodsOf returns the methods that a variable of type t has.
func methodsOf(t types.Type) []*types.Func {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if _, ok := types.Unalias(t).(*types.Named); !ok {
		return nil
	}
	if !types.IsInterface(t) {
		t = types.NewPointer(t)
	}
	var fs []*types.Func
	for m := range types.NewMethodSet(t).Methods() {
		fs = append(fs, m.Obj().(*types.Func))
	}
	return fs
}

// bound reports whether code has one of the methods of t as a value, that is
// called later: it goes on with the old value. value is whether m is used so.
func (s *steady) bound(t types.Type, value func(m string) bool) bool {
	if _, basic := t.Underlying().(*types.Basic); basic || isError(t) {
		return false
	}
	return slices.ContainsFunc(methodsOf(t), func(f *types.Func) bool { return value(f.Name()) })
}

// methods looks at the methods that code may call of what is at a place. Those
// of a struct, or of what points to one, only change fields, and Pointers has the
// names of these. Then something else points to the struct while they run: shared.
// But they can keep the pointer that they get.
func (s *steady) methods(at place, t types.Type) (why string, shared bool) {
	if isError(t) {
		return "", false
	}
	_, pointer := t.Underlying().(*types.Pointer)
	elem := t
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		elem = p.Elem()
	}
	n, ok := types.Unalias(elem).(*types.Named)
	if !ok {
		return "", false
	}
	_, isStruct := n.Underlying().(*types.Struct)
	for _, f := range methodsOf(t) {
		if !s.has("", at.name+"."+f.Name()) && !(at.embedded && s.uses.has("!"+f.Name())) {
			continue
		}
		_, byPointer := f.Signature().Recv().Type().Underlying().(*types.Pointer)
		if _, in := declarer(f); isStruct && s.ours(n) && !in {
			if s.changes(f) {
				return mayHave, false
			}
			continue
		}
		if isStruct && s.ours(n) {
			switch {
			case s.reads:
			case byPointer && !pointer && s.depth == 0 && !at.elem:
				return "code has a pointer to it", false // as for plain values
			case s.leaves(f) && (byPointer || !s.flat(n) || hidden(n, s.static())):
				if at.elem {
					return partly, false
				}
				return kept, false
			}
			shared = shared || byPointer
			continue
		}
		if s.ours(n) {
			if s.changes(f) {
				return mayHave, false
			}
			continue
		}
		if matches([]string{"Get", "Values", "Has", "Encode", "String", "Equal", "Len", "Is*", "To4", "To16"}, f.Name()) {
			continue
		}
		if _, isFunc := n.Underlying().(*types.Signature); isFunc && f.Name() == "ServeHTTP" {
			continue
		}
		if _, basic := n.Underlying().(*types.Basic); basic && !byPointer {
			continue
		}
		return mayHave, false
	}
	return "", shared
}

// declarer returns the type that declares the method f, and whether it is a
// struct. A struct also has the methods of what is embedded in it.
func declarer(f *types.Func) (t types.Type, isStruct bool) {
	t = f.Signature().Recv().Type()
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	_, isStruct = t.Underlying().(*types.Struct)
	return t, isStruct || types.IsInterface(t)
}

// changes reports whether the method f of a map, a slice or the like may change
// its receiver, or let others do that.
func (s *steady) changes(f *types.Func) bool {
	t, _ := declarer(f)
	_, byPointer := f.Signature().Recv().Type().Underlying().(*types.Pointer)
	n, ok := types.Unalias(t).(*types.Named)
	if byPointer || !ok || !s.ours(n) {
		return true
	}
	flat := func(ts ...types.Type) bool {
		return !slices.ContainsFunc(ts, func(t types.Type) bool { return !s.flat(t) })
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return false
	case *types.Signature:
		return !s.reads && s.static() && s.leaves(f)
	case *types.Map:
		writes, parts := s.uses.writes(n.Obj().Name(), f.Name())
		return writes || parts && !flat(u.Key(), u.Elem())
	case *types.Slice:
		writes, parts := s.uses.writes(n.Obj().Name(), f.Name())
		return writes || parts && !flat(u.Elem())
	case *types.Array:
		return !flat(u.Elem()) // it has a copy
	}
	return true
}

// leaves reports whether the receiver of f may go somewhere that outlives the
// call, itself and not only something in it.
func (s *steady) leaves(f *types.Func) bool {
	if f.Pkg() == nil || !s.own(f.Pkg().Path()) || s.leaks == nil {
		return true
	}
	recv, star := f.Signature().Recv().Type(), ""
	if p, ok := types.Unalias(recv).(*types.Pointer); ok {
		recv, star = p.Elem(), "*"
	}
	n, ok := types.Unalias(recv).(*types.Named)
	if !ok || n.TypeArgs() != nil || n.TypeParams() != nil {
		return true
	}
	name := n.Obj().Name() + "." + f.Name()
	if star != "" {
		name = "(*" + n.Obj().Name() + ")." + f.Name()
	}
	leaks, known := s.leaks(f.Pkg().Path()).Funcs[name]
	return !known || s.patched[obj.PathToPrefix(f.Pkg().Path())+"."+name] ||
		slices.ContainsFunc(leaks, func(l Leak) bool { return l.Param == 0 && l.Derefs == 0 })
}

// fields looks at what is in a struct. If code can get to it through a pointer,
// assigning to a field of that name somewhere may mean this one.
func (s *steady) fields(at place, t types.Type) string {
	u, ok := t.Underlying().(*types.Struct)
	if !ok {
		return mayHave
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if !s.ours(n) {
			return n.Obj().Pkg().Name() + "." + n.Obj().Name() + " may have state"
		}
		if at.shared && s.uses.assigned(n.Obj().Name()) {
			return mayHave
		}
	}
	s.depth++
	defer func() { s.depth-- }()
	for f := range u.Fields() {
		if f.Name() == "_" {
			continue
		}
		if why := s.part(place{name: f.Name(), embedded: f.Embedded(), shared: at.shared}, f.Type()); why != "" {
			if s.at == "" {
				s.at = f.Name()
			}
			return why
		}
	}
	return ""
}

// flat reports whether a copy of a value of type t has nothing in common with
// it that code can change.
func (s *steady) flat(t types.Type) bool {
	if _, ok := immutable[typeName(t)]; ok {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Basic, *types.Signature:
		return true
	case *types.Interface:
		return isError(t)
	case *types.Array:
		return s.flat(u.Elem())
	case *types.Struct:
		for f := range u.Fields() {
			if !s.flat(f.Type()) {
				return false
			}
		}
		return true
	}
	return false
}

func (s *steady) ours(n *types.Named) bool {
	return n.Obj().Pkg() != nil && s.own(n.Obj().Pkg().Path())
}

// immutable are types of the standard library whose values nothing changes but
// the methods that are listed. Some of these only return a part of the value.
var immutable = map[string]struct{ changes []string }{
	"*regexp.Regexp":            {[]string{"Longest", "UnmarshalText"}},
	"*strings.Replacer":         {},
	"*text/template.Template":   {templateChanges},
	"*html/template.Template":   {templateChanges},
	"*time.Location":            {},
	"time.Time":                 {[]string{"UnmarshalText", "UnmarshalJSON", "UnmarshalBinary", "GobDecode"}},
	"net/netip.Addr":            {[]string{"UnmarshalText", "UnmarshalBinary"}},
	"net/netip.AddrPort":        {[]string{"UnmarshalText", "UnmarshalBinary"}},
	"net/netip.Prefix":          {[]string{"UnmarshalText", "UnmarshalBinary"}},
	"*encoding/base64.Encoding": {},
	"*encoding/base32.Encoding": {},
	"reflect.Type":              {},
	"crypto/elliptic.Curve":     {},
	"crypto/mldsa.Parameters":   {},
}

var templateChanges = []string{"Lookup", "Templates", "New", "Parse", "ParseFiles", "ParseGlob", "ParseFS", "Funcs", "Delims", "Option", "AddParseTree"}

// typeName returns the name of a type as immutable has it, "" if it has none.
func typeName(t types.Type) string {
	star := ""
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t, star = p.Elem(), "*"
	}
	if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil {
		return star + n.Obj().Pkg().Path() + "." + n.Obj().Name()
	}
	return ""
}

func isError(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}

// short is the name of a variable without its package.
func short(name string) string { return name[strings.LastIndexByte(name, '.')+1:] }

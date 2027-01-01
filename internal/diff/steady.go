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
	seen map[types.Type]int // what elem looked at: 1, or 2 if it was shared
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
	if s.has("&", name) {
		if _, ok := t.Underlying().(*types.Struct); !ok || !s.reads || s.has("<", name) {
			return mayHave
		}
		if _, ok := immutable[typeName(t)]; ok {
			return mayHave
		}
		return s.elem(name, t, true)
	}
	return s.named(name, t)
}

// keeps reports whether the variable with the symbol name, of a package that pkg
// is or imports, is known to be as the initialization of the package left it.
func (s *steady) keeps(pkg *types.Package, name string) bool {
	in, v := symbolPackage(name)
	seen := map[*types.Package]bool{}
	var find func(p *types.Package) *types.Package
	find = func(p *types.Package) *types.Package {
		if p == nil || seen[p] {
			return nil
		}
		seen[p] = true
		if obj.PathToPrefix(p.Path()) == in {
			return p
		}
		for _, q := range p.Imports() {
			if r := find(q); r != nil {
				return r
			}
		}
		return nil
	}
	p := find(pkg)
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

// named looks at a variable, or at the fields of that name in any type.
func (s *steady) named(name string, t types.Type) string {
	if s.has("<", name) {
		return mayHave
	}
	if p, ok := t.Underlying().(*types.Pointer); ok && s.depth > 0 && s.made != nil && !s.made(p.Elem()) {
		return ""
	}
	if !s.reads && s.has("%", name) {
		return started
	}
	copied := s.has("@", name)
	if !s.reads && s.bound(t, func(m string) bool { return s.has("^", name+"."+m) }) {
		return kept
	}
	if k, ok := immutable[typeName(t)]; ok {
		for _, m := range k.changes {
			if s.has("", name+"."+m) {
				return mayHave
			}
		}
		if _, pointer := t.(*types.Pointer); pointer && copied && !s.reads {
			return kept
		}
		return ""
	}
	if why := s.methods(name, t); why != "" {
		return why
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		if u.Kind() == types.UnsafePointer {
			return mayHave
		}
	case *types.Interface:
		if !isError(t) {
			return opaque
		}
		s.errs = s.errs || s.depth > 0
	case *types.Signature:
		s.funcs = true
		if copied && !s.reads {
			return kept
		}
	case *types.Pointer:
		if copied && !s.reads {
			return kept
		}
		return s.elem(name, u.Elem(), true)
	case *types.Map:
		if copied {
			return kept
		}
		if why := s.part(name, u.Key()); why != "" {
			return why
		}
		return s.part(name, u.Elem())
	case *types.Slice:
		if copied {
			return kept
		}
		return s.part(name, u.Elem())
	case *types.Array:
		if copied && !s.flat(u.Elem()) {
			return kept
		}
		return s.part(name, u.Elem())
	case *types.Struct:
		if copied && !s.flat(t) {
			return kept
		}
		return s.elem(name, t, s.has("!", name))
	default:
		return mayHave
	}
	return ""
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

// methods looks at the methods that code calls of something of that name. Those
// of a struct, or of what points to one, only change fields that Pointers has.
// But they can keep the pointer that they get.
func (s *steady) methods(name string, t types.Type) string {
	if !s.has("!", name) || isError(t) {
		return ""
	}
	_, pointer := t.Underlying().(*types.Pointer)
	elem := t
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		elem = p.Elem()
	}
	n, ok := types.Unalias(elem).(*types.Named)
	if !ok {
		return ""
	}
	_, isStruct := n.Underlying().(*types.Struct)
	for _, f := range methodsOf(t) {
		if !s.has("", name+"."+f.Name()) {
			continue
		}
		_, byPointer := f.Signature().Recv().Type().Underlying().(*types.Pointer)
		if _, in := declarer(f); isStruct && s.ours(n) && !in {
			if s.changes(f) {
				return mayHave
			}
			continue
		}
		if isStruct && s.ours(n) {
			switch {
			case s.reads:
			case byPointer && !pointer && s.depth == 0:
				return "code has a pointer to it" // as for plain values
			case s.leaves(f) && !(!byPointer && s.flat(n)):
				return kept
			}
			continue
		}
		if !s.ours(n) && matches([]string{"Get", "Values", "Has", "Encode", "String", "Equal", "Len", "Is*", "To4", "To16"}, f.Name()) {
			continue
		}
		if _, basic := n.Underlying().(*types.Basic); basic && !byPointer {
			continue
		}
		return mayHave
	}
	return ""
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
// its receiver. Nothing that Pointers has tells.
func (s *steady) changes(f *types.Func) bool {
	t, _ := declarer(f)
	_, byPointer := f.Signature().Recv().Type().Underlying().(*types.Pointer)
	_, basic := t.Underlying().(*types.Basic)
	_, isFunc := t.Underlying().(*types.Signature)
	return byPointer || !basic && !isFunc
}

// embedded reports whether code may change an embedded field of type t by calling
// one of its methods on the struct.
func (s *steady) embedded(t types.Type) bool {
	return slices.ContainsFunc(methodsOf(t), func(f *types.Func) bool {
		_, isStruct := declarer(f)
		return !isStruct && s.uses.has("!"+f.Name()) && s.changes(f)
	})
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

// part looks at a part of something that has the name, such as an element, of
// which code can have a copy without a name that is known.
func (s *steady) part(name string, t types.Type) string {
	if p, ok := t.Underlying().(*types.Pointer); ok && s.made != nil && !s.made(p.Elem()) {
		return ""
	}
	if !s.reads && s.bound(t, func(m string) bool { return s.uses.has("^" + m) }) {
		return partly
	}
	if k, ok := immutable[typeName(t)]; ok {
		for _, m := range k.changes {
			if s.uses.has("!" + m) {
				return mayHave
			}
		}
		return ""
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		if u.Kind() == types.UnsafePointer {
			return mayHave
		}
		return ""
	case *types.Signature:
		s.funcs = true
		return ""
	case *types.Interface:
		if isError(t) {
			s.errs = true
			return ""
		}
		return opaque
	case *types.Struct:
		return s.elem(name, t, false)
	case *types.Array:
		return s.part(name, u.Elem())
	}
	if _, pointer := t.Underlying().(*types.Pointer); s.has("~", name) && !(pointer && s.reads) {
		return partly
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		for _, f := range methodsOf(t) {
			if !s.reads && s.uses.has("!"+f.Name()) && s.leaves(f) {
				return partly
			}
		}
		return s.elem(name, u.Elem(), true)
	case *types.Map:
		if why := s.part(name, u.Key()); why != "" {
			return why
		}
		return s.part(name, u.Elem())
	case *types.Slice:
		return s.part(name, u.Elem())
	}
	return mayHave
}

// elem looks at a struct. shared means that there is a pointer to it: then code
// that assigns to a field of that name may do so to this one.
func (s *steady) elem(name string, t types.Type, shared bool) string {
	u, ok := t.Underlying().(*types.Struct)
	if !ok {
		if shared {
			return mayHave // through the pointer
		}
		return s.part(name, t)
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if !s.ours(n) {
			return n.Obj().Pkg().Name() + "." + n.Obj().Name() + " may have state"
		}
		if shared && s.uses.assigned(n.Obj().Name()) {
			return mayHave
		}
	}
	how := 1
	if shared {
		how = 2
	}
	if s.seen == nil {
		s.seen = map[types.Type]int{}
	}
	if s.seen[t] >= how {
		return ""
	}
	s.seen[t] = how
	s.depth++
	defer func() { s.depth-- }()
	for f := range u.Fields() {
		if f.Name() == "_" {
			continue
		}
		if _, basic := f.Type().Underlying().(*types.Basic); basic && !shared && !f.Embedded() {
			continue // of a copy, or Pointers has the variable
		}
		if shared && s.has("&", f.Name()) {
			s.at = f.Name()
			return mayHave
		}
		if f.Embedded() && s.embedded(f.Type()) {
			s.at = f.Name()
			return mayHave
		}
		if why := s.named(f.Name(), f.Type()); why != "" {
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

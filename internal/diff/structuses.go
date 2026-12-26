package diff

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

// StructUses is what the source of a package does with values of struct types
// that an edit changes. A value with a pointer to one is none: that one is
// somewhere else.
type StructUses struct {
	// At has the functions, by where they start (position), and whether a
	// variable or an expression in one is such a value.
	At map[string]bool
	// Signatures are those that take or return one.
	Signatures map[string]bool
	// Vars are the package-level variables that have one from the start.
	Vars []string
	// Hidden are the reasons why the process can't tell where all values are.
	Hidden []string
}

// StructsIn looks at a package. files are its files, by the names that the
// object has for them, pkgPath is its path there, and archives the compiled
// packages by import path. changed are the types, by symbol name without the
// "type:".
func StructsIn(files map[string][]byte, pkgPath string, archives map[string]string, changed map[string]bool) (uses *StructUses, err error) {
	defer func() {
		// The importer panics if it doesn't know the format of an archive.
		if r := recover(); r != nil {
			uses, err = nil, fmt.Errorf("can't read the types of its imports: %v", r)
		}
	}()
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, f)
	}
	var first error
	conf := types.Config{
		Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			if archives[path] == "" {
				return nil, errors.New("no archive of " + path)
			}
			return openArchive(archives[path])
		}),
		Error: func(err error) {
			if first == nil {
				first = err
			}
		},
		Sizes: types.SizesFor("gc", runtime.GOARCH),
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{},
	}
	pkg, _ := conf.Check(pkgPath, fset, parsed, info)
	if first != nil {
		return nil, first
	}
	x := &structUses{
		StructUses: &StructUses{At: map[string]bool{}, Signatures: map[string]bool{}},
		fset:       fset, info: info, pkg: pkg, sizes: conf.Sizes, changed: changed,
		has: map[types.Type]bool{}, told: map[string]bool{}, seen: map[types.Type]bool{},
	}
	for _, f := range parsed {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if f := info.Defs[d.Name]; f != nil {
					x.function(d, f.Type(), d.Body)
				}
			case *ast.GenDecl:
				if d.Tok == token.VAR {
					for _, spec := range d.Specs {
						x.variables(spec.(*ast.ValueSpec))
					}
				}
			}
		}
	}
	slices.Sort(x.Hidden)
	return x.StructUses, nil
}

type structUses struct {
	*StructUses
	fset    *token.FileSet
	info    *types.Info
	pkg     *types.Package
	sizes   types.Sizes
	changed map[string]bool
	has     map[types.Type]bool
	told    map[string]bool
	seen    map[types.Type]bool // by hidden
}

// holds reports whether a value of type t has one of a changed type in it.
func (x *structUses) holds(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if in, ok := x.has[t]; ok {
		return in
	}
	x.has[t] = false
	in := false
	switch t := t.(type) {
	case *types.Named:
		if in = x.changed[typeSymbol(t)]; !in {
			in = x.holds(t.Underlying())
		}
	case *types.Struct:
		for f := range t.Fields() {
			in = in || x.holds(f.Type())
		}
	case *types.Array:
		in = x.holds(t.Elem())
	case *types.Tuple:
		for v := range t.Variables() {
			in = in || x.holds(v.Type())
		}
	}
	x.has[t] = in
	return in
}

// typeSymbol returns the symbol name of a named type that is not generic.
func typeSymbol(t *types.Named) string {
	if t.Obj().Pkg() == nil {
		return ""
	}
	return obj.PathToPrefix(t.Obj().Pkg().Path()) + "." + t.Obj().Name()
}

func (x *structUses) where(n ast.Node) string {
	p := x.fset.Position(n.Pos())
	return filepath.ToSlash(p.Filename) + ":" + strconv.Itoa(p.Line)
}

// function looks at a function or a function literal, and what it has inside.
func (x *structUses) function(n ast.Node, typ types.Type, body *ast.BlockStmt) {
	at := x.where(n)
	use := false
	if sig, ok := typ.(*types.Signature); ok {
		if use = x.holds(sig.Params()) || x.holds(sig.Results()) || sig.Recv() != nil && x.holds(sig.Recv().Type()); use {
			x.Signatures[at] = true
		}
	}
	if body != nil {
		use = x.within(body) || use
	}
	x.At[at] = x.At[at] || use // literals can start on the same line
}

// within reports whether there is a value in n itself, not in the literals.
func (x *structUses) within(n ast.Node) bool {
	use := false
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			x.function(n, x.info.TypeOf(n), n.Body)
			return false
		case *ast.Ident:
			if v, ok := x.info.ObjectOf(n).(*types.Var); ok && !v.IsField() {
				use = use || x.holds(v.Type())
				x.hidden(v.Type())
			}
			if in, ok := x.info.Instances[n]; ok {
				for t := range in.TypeArgs.Types() {
					use = use || x.holds(t)
					x.hidden(t)
					if x.holds(t) && !pointers(t) {
						x.hide("the runtime may not know the type of what generic code makes: " + x.name(t))
					}
				}
			}
		case *ast.CallExpr:
			x.raw(n)
		case *ast.CompositeLit:
			// In []*T{{}}, the type of {} is *T.
			if p, ok := x.info.TypeOf(n).Underlying().(*types.Pointer); ok {
				use = use || x.holds(p.Elem())
			}
		case *ast.SelectorExpr:
			if sel := x.info.Selections[n]; sel != nil && sel.Kind() == types.MethodVal {
				// p.M() with a pointer p copies the value for the method.
				recv := sel.Obj().Type().(*types.Signature).Recv()
				use = use || recv != nil && x.holds(recv.Type())
			}
		}
		if e, ok := n.(ast.Expr); ok {
			if tv, ok := x.info.Types[e]; ok {
				if tv.IsValue() {
					use = use || x.holds(tv.Type)
				}
				x.hidden(tv.Type)
			}
		}
		return true
	})
	return use
}

// raw is for a conversion of an unsafe.Pointer: what it points to can be outside
// the heap, in memory from mmap for example.
func (x *structUses) raw(n *ast.CallExpr) {
	if len(n.Args) != 1 || !x.info.Types[n.Fun].IsType() {
		return
	}
	if from, ok := x.info.TypeOf(n.Args[0]).Underlying().(*types.Basic); !ok || from.Kind() != types.UnsafePointer {
		return
	}
	t := x.info.TypeOf(n.Fun)
	for !x.holds(t) {
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		default:
			return
		}
	}
	x.hide("one that is made with unsafe may be outside the heap: " + x.name(t))
}

// RawNames returns the names in the files that use unsafe.Pointer. A type that
// is not among them had no value made with it there.
func RawNames(files map[string][]byte) []string {
	var out []string
	for name, src := range files {
		if !bytes.Contains(src, []byte("unsafe")) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			continue // it was compiled
		}
		var names []string
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				names = append(names, id.Name)
			}
			return true
		})
		if slices.Contains(names, "unsafe") && slices.Contains(names, "Pointer") || slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool {
			return i.Name != nil && i.Path.Value == `"unsafe"`
		}) {
			out = append(out, names...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// variables looks at package-level variables.
func (x *structUses) variables(spec *ast.ValueSpec) {
	for _, name := range spec.Names {
		if v, ok := x.info.Defs[name].(*types.Var); ok {
			x.hidden(v.Type())
			if x.holds(v.Type()) {
				x.Vars = append(x.Vars, name.Name)
			}
		}
	}
	for _, e := range spec.Values {
		// The compiler lays out composite literals with the variable. What
		// functions return is on the heap.
		if x.within(e) && !x.holdsAny(spec) {
			x.Vars = append(x.Vars, spec.Names[0].Name)
		}
	}
}

func (x *structUses) holdsAny(spec *ast.ValueSpec) bool {
	return slices.ContainsFunc(spec.Names, func(n *ast.Ident) bool {
		v, ok := x.info.Defs[n].(*types.Var)
		return ok && slices.Contains(x.Vars, v.Name())
	})
}

// hidden notes why values that belong to type t could be on the heap without
// their type.
func (x *structUses) hidden(t types.Type) {
	var visit func(t types.Type)
	visit = func(t types.Type) {
		if t == nil || x.seen[t] {
			return
		}
		x.seen[t] = true
		if x.holds(t) {
			x.small(t)
		}
		switch t := types.Unalias(t).(type) {
		case *types.Named:
			visit(t.Underlying())
		case *types.Pointer:
			visit(t.Elem())
		case *types.Slice:
			if x.holds(t.Elem()) && !pointers(t.Elem()) {
				x.hide("the runtime doesn't know the type of a slice without pointers in its elements: slice of " + x.name(t.Elem()))
			}
			visit(t.Elem())
		case *types.Chan:
			visit(t.Elem())
		case *types.Array:
			visit(t.Elem())
		case *types.Map:
			visit(t.Key())
			visit(t.Elem())
		case *types.Struct:
			for f := range t.Fields() {
				visit(f.Type())
			}
		case *types.Signature:
			visit(t.Params())
			visit(t.Results())
		case *types.Tuple:
			for v := range t.Variables() {
				visit(v.Type())
			}
		}
	}
	visit(t)
}

// small is for a type whose values can be on the heap as something else.
func (x *structUses) small(t types.Type) {
	if _, ok := types.Unalias(t).(*types.Tuple); ok {
		return
	}
	size := x.sizes.Sizeof(t)
	only := t.Underlying()
	for {
		if s, ok := only.(*types.Struct); ok && s.NumFields() == 1 {
			only = s.Field(0).Type().Underlying()
		} else if a, ok := only.(*types.Array); ok && a.Len() == 1 {
			only = a.Elem().Underlying()
		} else {
			break
		}
	}
	b, basic := only.(*types.Basic)
	_, slice := only.(*types.Slice)
	switch {
	case size < 16 && !pointers(t):
		// The runtime puts several into one block, or has them already.
	case slice, basic && b.Info()&types.IsString != 0:
		// In an interface they are a string or a []byte.
	default:
		return
	}
	x.hide("the values are too small to find: " + x.name(t))
}

func (x *structUses) hide(why string) {
	if !x.told[why] {
		x.told[why] = true
		x.Hidden = append(x.Hidden, why)
	}
}

func (x *structUses) name(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

// pointers reports whether values of type t have pointers in them.
func pointers(t types.Type) bool {
	switch t := t.Underlying().(type) {
	case *types.Basic:
		return t.Info()&types.IsString != 0 || t.Kind() == types.UnsafePointer
	case *types.Struct:
		for f := range t.Fields() {
			if pointers(f.Type()) {
				return true
			}
		}
		return false
	case *types.Array:
		return t.Len() > 0 && pointers(t.Elem())
	}
	return true
}

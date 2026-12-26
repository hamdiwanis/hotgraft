package diff

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"runtime"
	"slices"
)

// Constants are the constants of a package that number or name the values of
// something: those of a const block that uses iota, and those of a type that
// the package defines (type Status int, type Kind string).
//
// Constants are compiled into the code, so a patch changes them. But what the
// program has stored stays: if an edit puts a new name in front of Shipped, a
// Shipped in memory has the number that the new code knows as something else.
type Constants []Constant

// Constant is one of them.
type Constant struct {
	Name   string // F.name if a function F declares it
	Type   string
	Own    bool     // the package defines the type
	Blocks []string // the blocks with iota it is in, or was: the first name of each
	Values []string // the last is what it has, before it what it had earlier in the process
}

func (c Constant) value() string { return c.Values[len(c.Values)-1] }

func (c Constant) key() [2]string { return [2]string{c.Name, c.Type} }

// ConstantsIn returns the constants in the Go files of a package, in their
// order there. archives has the compiled packages by import path: a value can
// depend on another package. Constants whose value can't be told, because this
// program can't read the archive of a newer Go for example, are left out.
func ConstantsIn(files []string, archives map[string]string) (Constants, error) {
	var blocks []constBlock
	var parsed []*ast.File
	fset := token.NewFileSet()
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
			before := len(blocks)
			ast.Inspect(d, func(n ast.Node) bool {
				if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
					blocks = append(blocks, constBlock{g, within(d)})
				}
				return true
			})
			_, ok := d.(*ast.FuncDecl)
			return ok && len(blocks) == before // no need to check its body
		})
		parsed = append(parsed, f)
	}
	if len(blocks) == 0 {
		return nil, nil
	}
	// Reading the archives takes longer than all the rest, and hardly any
	// package needs them for its constants.
	out, unknown := constantsIn(blocks, fset, parsed, noImports{})
	if unknown {
		func() {
			// The importer panics if it doesn't know the format of an archive.
			defer func() { _ = recover() }()
			out, _ = constantsIn(blocks, fset, parsed, importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
				return openArchive(archives[path])
			}))
		}()
	}
	return out, nil
}

// openArchive opens a compiled package for go/importer. Go 1.28 marks the type
// information in it as private to the compiler, because go list -export names
// other files with it. It is the same as before.
func openArchive(file string) (io.ReadCloser, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 4096) // the mark is near the beginning
	n, _ := io.ReadFull(f, head)
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(readable(head[:n])), f), f}, nil
}

func readable(export []byte) []byte {
	return bytes.Replace(export, []byte("\n$$B\np"), []byte("\n$$B\nu"), 1)
}

// noImports is an importer without any packages.
type noImports struct{}

func (noImports) Import(path string) (*types.Package, error) {
	return nil, errors.New("not read")
}

// constBlock is a const declaration.
type constBlock struct {
	decl *ast.GenDecl
	in   string // what the names begin with (within)
}

// constantsIn returns the constants in blocks, which are in files. unknown is
// whether it left any out because it can't tell the value.
func constantsIn(blocks []constBlock, fset *token.FileSet, files []*ast.File, imports types.Importer) (out Constants, unknown bool) {
	conf := types.Config{
		Importer: imports,
		Error:    func(error) {}, // the compiler has checked the package, and functions are missing here
		Sizes:    types.SizesFor("gc", runtime.GOARCH),
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}}
	pkg, _ := conf.Check("p", fset, files, info)
	count := map[[2]string]int{}
	for _, b := range blocks {
		var names []*ast.Ident
		numbered, own := false, false // own is whether the type can be one of this package
		for _, spec := range b.decl.Specs {
			spec := spec.(*ast.ValueSpec)
			names = append(names, spec.Names...)
			for _, e := range append(spec.Values, spec.Type) {
				if e == nil {
					continue
				}
				ast.Inspect(e, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok {
						numbered, own = numbered || id.Name == "iota", true
					}
					_, other := n.(*ast.SelectorExpr) // 5 * time.Second
					return !other
				})
			}
		}
		var first []string
		if i := slices.IndexFunc(names, func(n *ast.Ident) bool { return n.Name != "_" }); numbered && i >= 0 {
			first = []string{b.in + names[i].Name}
		}
		for _, name := range names {
			obj, ok := info.Defs[name].(*types.Const)
			if !ok || obj.Val().Kind() == constant.Unknown {
				unknown = unknown || own
				continue
			}
			c := Constant{Name: name.Name, Type: types.TypeString(obj.Type(), types.RelativeTo(pkg)), Blocks: first, Values: []string{text(obj.Val())}}
			if t, ok := types.Unalias(obj.Type()).(*types.Named); ok && t.Obj().Pkg() == pkg {
				c.Own, c.Type = true, t.Obj().Name()
				if t.Obj().Parent() != pkg.Scope() {
					c.Type = b.in + c.Type
				}
			}
			if !c.Own && first == nil {
				continue
			}
			if c.Name != "_" {
				c.Name = b.in + c.Name
				if count[c.key()]++; count[c.key()] > 1 { // in another scope of the function
					c.Name += fmt.Sprintf("·%d", count[c.key()])
				}
			}
			out = append(out, c)
		}
	}
	return out, unknown
}

// within returns what the names of constants declared inside d begin with.
func within(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil && len(d.Recv.List) == 1 {
			return receiver(d.Recv.List[0].Type) + "." + d.Name.Name + "."
		}
		return d.Name.Name + "."
	case *ast.GenDecl: // a function literal in a variable's value
		if d.Tok == token.VAR && len(d.Specs) > 0 {
			return d.Specs[0].(*ast.ValueSpec).Names[0].Name + "."
		}
	}
	return ""
}

// text returns the value of a constant as Go code.
func text(v constant.Value) string {
	if v.Kind() == constant.Float {
		f, _ := constant.Float64Val(v)
		return fmt.Sprint(f)
	}
	return v.ExactString()
}

// With returns c, the constants of the running code and what they were earlier
// in the process, after a patch that brings the ones in now. Those that are
// gone stay: the program may still hold their values.
func (c Constants) With(now Constants) Constants {
	out := slices.Clone(c)
	at := map[[2]string]int{}
	for i, o := range out {
		at[o.key()] = i
	}
	for _, n := range now {
		i, ok := at[n.key()]
		switch {
		case n.Name == "_": // nothing holds its value
		case !ok:
			out = append(out, n)
		default:
			had := func(old, new []string) []string {
				return append(slices.DeleteFunc(slices.Clone(old), func(s string) bool { return slices.Contains(new, s) }), new...)
			}
			out[i] = Constant{n.Name, n.Type, n.Own, had(out[i].Blocks, n.Blocks), had(out[i].Values, n.Values)}
		}
	}
	return out
}

// Renumbered looks for a value that one name had in c, the constants of the
// running process, and that belongs to another name of the same block or type
// in now, the constants of the new code. If there is one, it returns the first
// name, the value and the other name.
//
// If the one name is gone and the other is new, the constant was renamed,
// which is fine. Neither does it count if the other name had the value before:
// const Default = Info, which becomes Debug, takes nothing from Info.
func (c Constants) Renumbered(now Constants) (name, value, owner string) {
	had, has := map[[2]string]Constant{}, map[[2]string]string{}
	for _, o := range c {
		had[o.key()] = o
	}
	for _, n := range now {
		has[n.key()] = n.value()
	}
	all := map[[2]string]Constant{}
	owners := map[[2]string][]Constant{} // by value and type
	for _, a := range c.With(now) {
		all[a.key()] = a
		for _, v := range a.Values {
			owners[[2]string{v, a.Type}] = append(owners[[2]string{v, a.Type}], a)
		}
	}
	for _, n := range now {
		v := n.value()
		old, moved := had[n.key()]
		if slices.Contains(old.Values, v) {
			continue
		}
		if a, ok := all[n.key()]; ok {
			n = a
		}
		for _, o := range owners[[2]string{v, n.Type}] {
			if !n.Own && !slices.ContainsFunc(o.Blocks, func(b string) bool { return slices.Contains(n.Blocks, b) }) {
				continue
			}
			if cur, ok := has[o.key()]; ok && cur != v || !ok && moved {
				return o.Name, v, n.Name
			}
		}
	}
	return "", "", ""
}

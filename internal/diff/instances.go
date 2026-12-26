package diff

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// The compiler says for each instance of a generic function where its
// parameters go, but not which of them it calls and what for. That counts too:
// a function that is passed on may return the address of a variable on the
// stack of the function around it, as long as nobody uses what it returns.
//
// So the source has to tell. Without types it can't always, and the code of the
// instance helps: a call of a method has the method's name in it, and one of a
// function in a variable doesn't. What stays open is a Leak that is Maybe there.
// In a new version that counts, and in an old one it does not.

// Generic describes a generic function.
type Generic struct {
	File    string // that it is in
	Params  []Param
	Results []string // the names of the variables for them
	// Dynamic is whether it uses what a function returns that may come from any
	// parameter. Methods is whether it does if something that looks like the
	// call of a method calls a function in a field.
	Dynamic, Methods bool `json:",omitempty"`
}

// Param is a parameter of a generic function.
type Param struct {
	Name  string
	Calls string `json:",omitempty"` // whether what it returns is used: always, maybe or ""
	// Func is how many pointers at least lead from it to a function whose
	// result can be an address, -1 if its type has none.
	Func int
}

const (
	always = "always"
	maybe  = "maybe"
)

// Flow is what the compiler says about a variable of an instance.
type Flow struct {
	Pos    string
	Var    string
	To     string `json:",omitempty"` // a variable or {heap}; "" if Var itself is on the heap
	Derefs int    `json:",omitempty"`
}

func (r *leakReports) instance(name, pos, from, to string, derefs int) {
	// The compiler puts the name of a package before those of its variables.
	plain := func(s string) string { return s[strings.LastIndex(s, ".")+1:] }
	if from == ".dict" || strings.HasSuffix(from, "..dict") {
		return // what the callers pass for the type arguments is never on a stack
	}
	if !strings.HasPrefix(to, "{") {
		to = plain(to)
	}
	r.instances[name] = append(r.instances[name], Flow{pos, plain(from), to, derefs})
}

// noArgs replaces the type arguments in a function's name by [].
func noArgs(name string) string {
	var sb strings.Builder
	depth, quoted := 0, false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case quoted: // the tag of a field
			if c == '\\' {
				i++
			}
			quoted = c != '"'
			continue
		case c == '"':
			quoted = true
			continue
		case c == ']':
			depth--
		}
		if depth == 0 {
			sb.WriteByte(c)
		}
		if c == '[' {
			depth++
		}
	}
	return sb.String()
}

// cutPackage splits the name of a function into the symbol prefix of its package
// and its name there.
func cutPackage(symbol string) (prefix, name string) {
	head := symbol
	if i := strings.IndexAny(symbol, "[("); i >= 0 {
		head = symbol[:i]
	}
	slash := strings.LastIndexByte(head, '/') + 1
	i := strings.IndexByte(head[slash:], '.')
	if i < 0 {
		return "", symbol
	}
	return symbol[:slash+i], symbol[slash+i+1:]
}

// leaks returns where the parameters of an instance go, by what the compiler
// says about it.
func (g Generic) leaks(flows []Flow) []Leak {
	unknown := []Leak{{}}
	var out []Leak
	for _, f := range flows {
		file := f.Pos
		for range 2 { // the line and the column
			file = file[:max(0, strings.LastIndexByte(file, ':'))]
		}
		if file != g.File {
			return unknown // or it is another package's function with this name
		}
		i := slices.IndexFunc(g.Params, func(p Param) bool { return p.Name == f.Var })
		if i < 0 {
			if f.To == "" {
				continue // a variable in the body
			}
			return unknown
		}
		l := Leak{Param: i, Name: f.Var, To: heap, Derefs: f.Derefs}
		if f.To == "" {
			// Another variable with the name can be meant.
			l.Maybe = !slices.ContainsFunc(flows, func(o Flow) bool { return o.To != "" && o.Pos == f.Pos && o.Var == f.Var })
		}
		if n := slices.Index(g.Results, f.To); n >= 0 {
			l.To = strconv.Itoa(n)
			if slices.ContainsFunc(flows, func(o Flow) bool { return o.To == "" && o.Var == f.To }) {
				l.To, l.Maybe = heap, true // the result, or a variable with its name
			}
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	for i, p := range g.Params {
		if p.Calls != "" {
			out = append(out, Leak{i, p.Name, call, 0, p.Calls == maybe})
		}
	}
	return out
}

// instance returns where the parameters of the instance name of a generic
// function go, before and now. ok is false if that is unknown. rs are the
// results of all packages that a save compiled.
func (r *Result) instance(name string, rs []*Result) (old, now []Leak, ok bool) {
	g, own, ok := genericOf(name, rs)
	if !ok || r.newLeaks().Funcs == nil {
		return nil, nil, false
	}
	_, short := cutPackage(name)
	old = own.oldLeaks().Generic[noArgs(short)].leaks(r.oldLeaks().Instances[short])
	now = g.leaks(r.newLeaks().Instances[short])
	if g.uses(r, name, rs) {
		for i, p := range g.Params {
			if p.Func >= 0 {
				now = append(now, Leak{i, p.Name, call, p.Func, true})
			}
		}
	}
	return old, now, true
}

// uses reports whether name, an instance of g in the new object of r, may use what
// a function returns that comes from any of its parameters. Those that it calls
// itself (Param.Calls) don't count.
func (g Generic) uses(r *Result, name string, rs []*Result) bool {
	return g.Dynamic || g.Methods && r.new.dynamic(name) || r.passes(name, rs, map[string]bool{name: true})
}

// genericOf returns the generic function that name is an instance of, and the
// result for the package that declares it.
func genericOf(name string, rs []*Result) (g Generic, own *Result, ok bool) {
	prefix, short := cutPackage(name)
	for _, r := range rs {
		if r.prefix == prefix {
			g, ok = r.newLeaks().Generic[noArgs(short)]
			return g, r, ok
		}
	}
	return Generic{}, nil, false
}

// passes reports whether a function that name calls may use what a function
// returns that it is passed, itself or in turn. Those in seen are left out.
func (r *Result) passes(name string, rs []*Result, seen map[string]bool) bool {
	return slices.ContainsFunc(r.new.calls(name, func(string) bool { return true }), func(f string) bool {
		if seen[f] {
			return false
		}
		seen[f] = true
		if _, closure := r.new.tree.parent[f]; closure && seen[r.new.tree.root(f)] {
			return false // counts as the function around it
		}
		prefix, short := cutPackage(f)
		for _, o := range rs {
			if leaks, ok := o.newLeaks().Funcs[short]; ok && o.prefix == prefix {
				return slices.ContainsFunc(leaks, func(l Leak) bool { return l.To == call || l.To == "" })
			}
		}
		if _, here := r.new.syms[f]; !here {
			return r.export == nil || calledIn(r.export, prefix, short)
		}
		uses := r.new.dynamic(f)
		if g, _, ok := genericOf(f, rs); ok && r.newLeaks().Funcs != nil {
			uses = g.Dynamic || g.Methods && uses || slices.ContainsFunc(g.Params, func(p Param) bool { return p.Calls != "" })
		}
		return uses || r.passes(f, rs, seen)
	})
}

// dynamic reports whether the code of name, or of a closure in it, calls
// something that it does not name: a function in a variable or a method through
// an interface. Those that it defers can look like that too.
func (s *side) dynamic(name string) bool {
	for _, r := range s.syms[name].Reloc {
		if r.Type == reloctype.R_CALLIND {
			return true
		}
	}
	// What a call returns that is deferred, or a goroutine of its own, is lost.
	return slices.ContainsFunc(s.tree.children[name], func(c string) bool { return s.wrapper(c) == "" && s.dynamic(c) })
}

// calledIn reports whether a function of another package may use what a function
// returns that it is passed, by the package's export data.
func calledIn(export func(pkgPath string) ([]byte, error), prefix, name string) bool {
	pkgPath, err := objabi.PrefixToPath(prefix)
	if err != nil {
		return true
	}
	data, err := export(pkgPath)
	if err != nil {
		return true
	}
	object, method, _ := strings.Cut(strings.TrimPrefix(name, "(*"), ".")
	object = strings.TrimSuffix(object, ")")
	if !takesFunc(data, pkgPath, object, method) {
		return false
	}
	// The notes are those of all methods, if it is one.
	notes, err := readNotes(data)
	n, ok := notes[pkgPath+"."+object]
	return err != nil || !ok || slices.ContainsFunc(n.numbers, func(i uint64) bool {
		leaks, ok := strings.CutPrefix(n.note[i], notePrefix)
		return ok && len(leaks) > 2 && leaks[2] != 0
	})
}

// takesFunc reports whether a function, or a method of object, has a parameter
// that a function whose result can be an address may be in.
func takesFunc(export []byte, pkgPath, object, method string) (takes bool) {
	// The importer panics if it doesn't know the format.
	defer func() {
		if recover() != nil {
			takes = true
		}
	}()
	pkg, err := importer.ForCompiler(token.NewFileSet(), "gc", func(string) (io.ReadCloser, error) {
		head := fmt.Sprintf("!<arch>\n%-16s%-12d%-6d%-6d%-8o%-10d`\n", "__.PKGDEF", 0, 0, 0, 0o644, len(export))
		return io.NopCloser(io.MultiReader(strings.NewReader(head), bytes.NewReader(readable(export)))), nil
	}).Import(pkgPath)
	if err != nil {
		return true
	}
	o := pkg.Scope().Lookup(object)
	if o != nil && method != "" {
		o, _, _ = types.LookupFieldOrMethod(o.Type(), true, pkg, method)
	}
	f, ok := o.(*types.Func)
	if !ok {
		return true
	}
	sig := f.Signature()
	return sig.Recv() != nil && hasFunc(sig.Recv().Type(), nil) || hasFunc(sig.Params(), nil)
}

// hasFunc is leadsToFunc for a type that is known: whether there is any.
func hasFunc(t types.Type, seen []*types.Named) bool {
	switch t := types.Unalias(t).(type) {
	case *types.Basic:
		return t.Kind() == types.UnsafePointer
	case *types.Named:
		return !slices.Contains(seen, t) && hasFunc(t.Underlying(), append(seen, t))
	case *types.Pointer:
		return hasFunc(t.Elem(), seen)
	case *types.Slice:
		return hasFunc(t.Elem(), seen)
	case *types.Array:
		return hasFunc(t.Elem(), seen)
	case *types.Chan:
		return hasFunc(t.Elem(), seen)
	case *types.Map:
		return hasFunc(t.Key(), seen) || hasFunc(t.Elem(), seen)
	case *types.Tuple:
		return slices.ContainsFunc(slices.Collect(t.Variables()), func(v *types.Var) bool { return hasFunc(v.Type(), seen) })
	case *types.Struct:
		return slices.ContainsFunc(slices.Collect(t.Fields()), func(v *types.Var) bool { return hasFunc(v.Type(), seen) })
	case *types.Signature:
		return slices.ContainsFunc(slices.Collect(t.Results().Variables()), func(v *types.Var) bool {
			b, ok := v.Type().Underlying().(*types.Basic)
			return !ok || b.Kind() == types.UnsafePointer || b.Info()&types.IsString != 0
		})
	}
	return true
}

// genericFunc describes a generic function.
func (s *sourceFile) genericFunc(fd *ast.FuncDecl) Generic {
	g := Generic{File: filepath.ToSlash(s.fset.Position(fd.Pos()).Filename)}
	for i, id := range idents(fd.Type.Results) {
		if id.Name == "_" {
			id = &ast.Ident{Name: "~r" + strconv.Itoa(i)}
		}
		g.Results = append(g.Results, id.Name)
	}
	params, kinds := s.params(fd)
	for i, id := range params {
		g.Params = append(g.Params, Param{Name: id.Name, Func: s.leadsToFunc(kinds[i])})
		if id.Name == "_" {
			g.Params[i].Func = -1
		}
	}
	if fd.Body == nil {
		g.Dynamic = true
		return g
	}

	var around []ast.Node
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil {
			around = around[:len(around)-1]
			return true
		}
		if c, ok := n.(*ast.CallExpr); ok {
			switch around[len(around)-1].(type) {
			case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
				// It does not use what the function returns.
			default:
				fun := ast.Unparen(c.Fun)
				switch x := fun.(type) { // of foo[int](1), or of functions[1](1)
				case *ast.IndexExpr:
					fun = x.X
				case *ast.IndexListExpr:
					fun = x.X
				}
				switch x := fun.(type) {
				case *ast.Ident:
					i := slices.IndexFunc(params, func(p *ast.Ident) bool { return x.Obj != nil && p.Obj == x.Obj })
					switch {
					case !s.local(x):
						// It is not from a parameter.
					case i < 0 || fun != ast.Unparen(c.Fun):
						g.Dynamic = true
					case g.Params[i].Func >= 0:
						if s.keepsResult(c, around, kinds[i]) {
							g.Params[i].Calls = always
						} else if g.Params[i].Calls == "" {
							g.Params[i].Calls = maybe
						}
						if s.uses(x.Obj, fd.Body, false) != "" { // it may be another one by then
							g.Dynamic = true
						}
					}
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); !ok || s.local(id) {
						g.Methods = true
					}
				case *ast.FuncLit, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StructType:
				default:
					g.Dynamic = true
				}
			}
		}
		around = append(around, n)
		return true
	})
	return g
}

// params returns the parameters of a function and their types. The receiver is
// the first.
func (s *sourceFile) params(fd *ast.FuncDecl) (ids []*ast.Ident, kinds []ast.Expr) {
	for _, l := range []*ast.FieldList{fd.Recv, fd.Type.Params} {
		if l != nil {
			for _, f := range l.List {
				kinds = append(kinds, slices.Repeat([]ast.Expr{f.Type}, max(1, len(f.Names)))...)
			}
		}
	}
	return append(idents(fd.Recv), idents(fd.Type.Params)...), kinds
}

// local reports whether id is a variable that is declared in a function.
func (s *sourceFile) local(id *ast.Ident) bool {
	return id.Obj != nil && id.Obj.Kind == ast.Var && s.file.Scope.Lookup(id.Name) != id.Obj
}

// leadsToFunc returns Param.Func for a type. A type that it does not know can
// have a function in it, and so can what is in an interface.
func (s *sourceFile) leadsToFunc(t ast.Expr) int {
	pointer := func(to ast.Expr) int {
		if s.leadsToFunc(to) < 0 {
			return -1
		}
		return 1
	}
	switch t := t.(type) {
	case *ast.ParenExpr:
		return s.leadsToFunc(t.X)
	case *ast.Ident:
		if t.Obj == nil && (noAddress[t.Name] || t.Name == "string") {
			return -1
		}
	case *ast.StarExpr:
		return pointer(t.X)
	case *ast.Ellipsis:
		return pointer(t.Elt)
	case *ast.ChanType:
		return pointer(t.Value)
	case *ast.MapType:
		return max(pointer(t.Key), pointer(t.Value))
	case *ast.ArrayType:
		if t.Len == nil {
			return pointer(t.Elt)
		}
		return s.leadsToFunc(t.Elt)
	case *ast.FuncType:
		if t.Results == nil {
			return -1
		}
		for _, f := range t.Results.List {
			if id, ok := f.Type.(*ast.Ident); !ok || id.Obj != nil || !noAddress[id.Name] {
				return 0
			}
		}
		return -1
	}
	return 0
}

// noAddress has the types whose values have no address in them.
var noAddress = map[string]bool{
	"bool": true, "byte": true, "rune": true, "uintptr": true, "float32": true, "float64": true, "complex64": true, "complex128": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true, "uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
}

// keepsResult reports whether the compiler surely counts what c returns, the
// call of a parameter of type t, as used: around are the nodes it is in, from
// the body of the function. The compiler leaves out code that never runs.
func (s *sourceFile) keepsResult(c *ast.CallExpr, around []ast.Node, t ast.Expr) bool {
	if _, ok := t.(*ast.FuncType); !ok {
		return false
	}
	var x ast.Node = c
	i := len(around) - 1
	if a, ok := around[i].(*ast.CallExpr); ok { // append(s, f())
		id, ok := a.Fun.(*ast.Ident)
		if !ok || id.Name != "append" || id.Obj != nil || a.Ellipsis.IsValid() || a.Args[0] == c {
			return false
		}
		x = a
		i--
	}
	blank := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "_" }
	switch p := around[i].(type) {
	case *ast.ReturnStmt:
	case *ast.AssignStmt:
		to := p.Lhs
		if len(p.Rhs) > 1 {
			j := slices.IndexFunc(p.Rhs, func(e ast.Expr) bool { return e == x })
			to = p.Lhs[max(0, j):][:1]
		}
		if p.Tok != token.ASSIGN && p.Tok != token.DEFINE || slices.ContainsFunc(to, blank) {
			return false
		}
	default:
		return false
	}
	for ; i > 0; i-- {
		switch p := around[i-1].(type) {
		case *ast.BlockStmt:
			for _, before := range p.List {
				if before == around[i] {
					break
				}
				if s.mayEnd(before) {
					return false
				}
			}
		case *ast.RangeStmt:
		case *ast.ForStmt:
			if p.Cond != nil && !s.varies(p.Cond) {
				return false
			}
		case *ast.IfStmt:
			if !s.varies(p.Cond) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// mayEnd reports whether the compiler may see that what comes after a statement
// never runs.
func (s *sourceFile) mayEnd(st ast.Stmt) bool {
	switch st := st.(type) {
	case *ast.IfStmt:
		if st.Else == nil && s.varies(st.Cond) {
			return false
		}
	case *ast.ForStmt:
		if st.Cond != nil {
			return false
		}
	case *ast.RangeStmt, *ast.DeferStmt, *ast.GoStmt:
		return false
	}
	ends := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt, *ast.BranchStmt, *ast.ForStmt:
			ends = true
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "panic" {
				ends = true
			}
		}
		return !ends
	})
	return ends
}

// varies reports whether a condition is surely not a constant, also not in part.
func (s *sourceFile) varies(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return s.local(e)
	case *ast.ParenExpr:
		return s.varies(e.X)
	case *ast.SelectorExpr:
		return s.varies(e.X)
	case *ast.StarExpr:
		return s.varies(e.X)
	case *ast.IndexExpr:
		return s.varies(e.X)
	case *ast.UnaryExpr:
		return s.varies(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.LAND || e.Op == token.LOR {
			return s.varies(e.X) && s.varies(e.Y)
		}
		return s.varies(e.X) || s.varies(e.Y)
	}
	return false
}

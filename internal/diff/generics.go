package diff

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Generics is what the Go files of a package say about its generic types.
//
// The packages that use an instance of a generic type compile it for
// themselves. The package that declares it has nothing of it in its object,
// and those that have values of it need not have a type descriptor: one on the
// stack or in another struct does without. So the objects don't always tell
// that the layout changed, and the declarations are compared instead.
type Generics struct {
	// types are the declarations that decide the layout of types that a type
	// parameter is in: the generic types, and the types declared in generic
	// functions ("F.T"). Interfaces are there for what they are as a constraint.
	types map[string]typeDecl
	// others are the declarations that those can depend on: constants in the
	// length of an array, what aliases stand for.
	others map[string]decl
	// uses is what each generic function and type mentions, a type's methods
	// included: generic functions and types of the package, and anything of
	// others. What the rest of the package mentions is under "".
	uses map[string]map[declName]bool
}

// decl is a declaration as text that is the same if the declaration means the
// same: a type parameter is its number, and comments and line breaks are not in
// it. refs are the declarations outside functions that it mentions.
type decl struct {
	text string
	refs []declName
}

type typeDecl struct {
	decl
	in string // the generic function or type that it belongs to, as in Generics.uses
}

// declName names a declaration. pkg is the import path, or "" for the package
// that mentions it.
type declName struct{ pkg, name string }

// GenericTypes returns the declarations of the generic types that a program
// may have an instance of, by import path and name, with everything that their
// layout depends on. pkgs are the packages of the program, by import path. Any
// instance begins with code that is not generic, which mentions a generic
// function or type, which may mention others: so one that no such code leads to
// has none. Of the packages in open, others may use everything.
func GenericTypes(pkgs map[string]*Generics, open ...string) map[string]map[string]string {
	used := map[declName]bool{}
	var use func(n declName)
	use = func(n declName) {
		if g := pkgs[n.pkg]; g != nil && !used[n] {
			used[n] = true
			for m := range g.uses[n.name] {
				use(m.from(n.pkg))
			}
		}
	}
	for pkg := range pkgs {
		use(declName{pkg, ""})
	}
	for _, pkg := range open {
		for name := range pkgs[pkg].uses {
			use(declName{pkg, name})
		}
	}
	out := map[string]map[string]string{}
	for pkg, g := range pkgs {
		out[pkg] = map[string]string{}
		for name, t := range g.types {
			if used[declName{pkg, t.in}] {
				out[pkg][name] = t.full(pkgs, pkg)
			}
		}
	}
	return out
}

func (n declName) from(pkg string) declName {
	if n.pkg == "" {
		n.pkg = pkg
	}
	return n
}

// full returns the text of d, which is in pkg, with those of the constants and
// aliases it depends on. A generic type that it mentions is compared itself,
// and so is the type descriptor of one that is not generic.
func (d decl) full(pkgs map[string]*Generics, pkg string) string {
	var sb strings.Builder
	seen := map[declName]bool{}
	var add func(d decl, pkg string)
	add = func(d decl, pkg string) {
		sb.WriteString(d.text)
		for _, n := range d.refs {
			n = n.from(pkg)
			g := pkgs[n.pkg]
			if g == nil || seen[n] {
				continue
			}
			seen[n] = true
			if o, ok := g.others[n.name]; ok {
				sb.WriteString("\n" + n.name + " = ")
				add(o, n.pkg)
			}
		}
	}
	add(d, pkg)
	return sb.String()
}

// ReadGenerics reads the Go files of a package.
func ReadGenerics(files []string) (*Generics, error) {
	r := &genericsReader{
		Generics: Generics{types: map[string]typeDecl{}, others: map[string]decl{}, uses: map[string]map[declName]bool{}},
		global:   map[*ast.Object]bool{},
		declared: map[string]bool{},
		params:   map[*ast.Object]int{},
		consts:   map[*ast.ValueSpec]constSpec{},
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return nil, err
		}
		qualify(f)
		parsed = append(parsed, f)
		r.prepare(f)
	}
	for _, f := range parsed {
		for _, d := range f.Decls {
			r.read(d)
		}
	}
	for _, uses := range r.uses {
		maps.DeleteFunc(uses, func(n declName, _ bool) bool { return n.pkg == "" && r.uses[n.name] == nil })
	}
	g := r.Generics // without the rest of r, which has all of the source
	return &g, nil
}

type genericsReader struct {
	Generics
	global   map[*ast.Object]bool // declared outside functions
	declared map[string]bool      // their names, in all files
	params   map[*ast.Object]int  // the type parameters, numbered
	consts   map[*ast.ValueSpec]constSpec
}

// constSpec is where a constant has its type and value from: in a group, a
// line without them repeats those before it.
type constSpec struct {
	*ast.ValueSpec
	iota int
}

func (r *genericsReader) prepare(f *ast.File) {
	for name, obj := range f.Scope.Objects {
		r.global[obj], r.declared[name] = true, true
	}
	numberTypeParams(f, r.params)
	ast.Inspect(f, func(n ast.Node) bool {
		if d, ok := n.(*ast.GenDecl); ok && d.Tok == token.CONST {
			var from *ast.ValueSpec
			for i, s := range d.Specs {
				s := s.(*ast.ValueSpec)
				if s.Type != nil || s.Values != nil {
					from = s
				}
				if from != nil {
					r.consts[s] = constSpec{from, i}
				}
			}
		}
		return true
	})
}

// numberTypeParams adds the type parameters of the declarations in f to params,
// each with its place in the list. Those of a generic method come after those
// of its receiver.
func numberTypeParams(f *ast.File, params map[*ast.Object]int) {
	number := func(n int, l *ast.FieldList) {
		if l == nil {
			return
		}
		for _, f := range l.List {
			for _, id := range f.Names {
				params[id.Obj] = n
				n++
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			number(0, n.TypeParams)
		case *ast.FuncDecl:
			recv := receiverParams(n)
			number(len(recv), n.Type.TypeParams)
			if len(recv) == 0 {
				return true
			}
			// The parser finds these, but leaves them without an object.
			objs := map[string]*ast.Object{}
			for i, id := range recv {
				objs[id.Name] = ast.NewObj(ast.Typ, id.Name)
				params[objs[id.Name]] = i
			}
			var set func(n ast.Node) bool
			set = func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					ast.Inspect(n.X, set)
					return false
				case *ast.Ident:
					if n.Obj == nil {
						n.Obj = objs[n.Name]
					}
				}
				return true
			}
			ast.Inspect(n, set)
		}
		return true
	})
}

// receiverParams returns the type parameters that the receiver of a method
// declares.
func receiverParams(fd *ast.FuncDecl) (params []*ast.Ident) {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return nil
	}
	ast.Inspect(fd.Recv.List[0].Type, func(n ast.Node) bool {
		var args []ast.Expr
		switch n := n.(type) {
		case *ast.IndexExpr:
			args = []ast.Expr{n.Index}
		case *ast.IndexListExpr:
			args = n.Indices
		}
		for _, a := range args {
			if id, ok := a.(*ast.Ident); ok {
				params = append(params, id)
			}
		}
		return true
	})
	return params
}

// read records a declaration outside functions.
func (r *genericsReader) read(d ast.Decl) {
	switch d := d.(type) {
	case *ast.FuncDecl:
		name, in := d.Name.Name, ""
		generic := d.Type.TypeParams != nil
		if d.Recv != nil && len(d.Recv.List) == 1 {
			typ := receiver(d.Recv.List[0].Type)
			name = typ + "." + name
			if receiverParams(d) != nil {
				generic, in = true, typ
			}
		} else {
			r.others[name] = r.decl(nil, d.Type) // unsafe.Sizeof(f()) is a constant
			if generic {
				in = name
			}
		}
		r.use(in, d)
		r.local(name, in, generic, d)
	case *ast.GenDecl:
		for _, s := range d.Specs {
			switch s := s.(type) {
			case *ast.TypeSpec:
				in := ""
				if s.TypeParams != nil {
					in = s.Name.Name
				}
				r.use(in, s)
				if s.Assign.IsValid() {
					r.others[s.Name.Name] = r.decl(s.TypeParams, s.Type)
					continue
				}
				t, ok := s.Type.(*ast.InterfaceType)
				if ok {
					c := r.constraint(t)
					r.others[s.Name.Name], r.types[s.Name.Name] = c, typeDecl{c, in}
				}
				if s.TypeParams != nil && (!ok || r.others[s.Name.Name].text != onlyConstraint) {
					d := r.decl(s.TypeParams, s.Type)
					if _, ok := s.Type.(*ast.StructType); ok {
						d.text = genericStruct + d.text
					}
					r.types[s.Name.Name] = typeDecl{d, in}
				}
			case *ast.ValueSpec:
				r.use("", s)
				for i, n := range s.Names {
					w := declWriter{r: r}
					w.value(s, i)
					r.others[n.Name] = decl{w.String(), w.refs}
				}
				r.local(s.Names[0].Name, "", false, s)
			}
		}
	}
}

// use records what n, which belongs to in, mentions.
func (r *genericsReader) use(in string, n ast.Node) {
	uses := r.uses[in]
	if uses == nil {
		uses = map[declName]bool{}
		r.uses[in] = uses
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok {
				for _, d := range r.names(id, n.Sel.Name) {
					uses[d] = true
				}
			} else {
				r.use(in, n.X)
			}
			return false
		case *ast.Ident:
			for _, d := range r.names(n, n.Name) {
				uses[d] = true
			}
		}
		return true
	})
}

// names returns the declarations outside functions that id can stand for. If
// it can be a package (see qualify), that is sel in the package.
func (r *genericsReader) names(id *ast.Ident, sel string) []declName {
	if id.Obj != nil && !r.global[id.Obj] {
		return nil
	}
	name, quoted, _ := strings.Cut(id.Name, `"`)
	sel, _, _ = strings.Cut(sel, `"`)
	var out []declName
	if name != "" {
		out = append(out, declName{"", name})
	}
	paths, _ := strconv.Unquote(`"` + quoted)
	for _, p := range strings.Fields(paths) {
		out = append(out, declName{p, sel})
	}
	return out
}

// local records the types declared in the function or variable name, which
// belongs to in.
func (r *genericsReader) local(name, in string, generic bool, n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		if t, ok := n.(*ast.TypeSpec); ok && !t.Assign.IsValid() && (generic || t.TypeParams != nil) {
			key := name + "." + t.Name.Name
			for i := 2; r.types[key].text != ""; i++ {
				key = fmt.Sprintf("%s.%s#%d", name, t.Name.Name, i)
			}
			r.types[key] = typeDecl{r.decl(t.TypeParams, t.Type), in}
		}
		return true
	})
}

// onlyConstraint is the text of an interface that lists types.
const onlyConstraint = "constraint"

// genericStruct begins the text of a generic struct type declared outside
// functions.
const genericStruct = "struct "

// StructChanged reports whether was and now, texts that GenericTypes returned for
// a type, are of a struct type both times that is declared outside functions.
func StructChanged(was, now string) bool {
	return strings.HasPrefix(was, genericStruct) && strings.HasPrefix(now, genericStruct)
}

// constraint returns what matters of an interface that a type parameter has to
// implement. If it lists types, code that is compiled for a pointer is for that
// one, and else for all pointers.
func (r *genericsReader) constraint(t *ast.InterfaceType) decl {
	w := declWriter{r: r}
	w.WriteString("interface ")
	for _, f := range t.Methods.List {
		if len(f.Names) > 0 {
			continue
		}
		switch f.Type.(type) {
		case *ast.BinaryExpr, *ast.UnaryExpr:
			return decl{text: onlyConstraint}
		}
		w.write(f.Type)
	}
	return decl{w.String(), w.refs}
}

// decl returns the text of a type, with its type parameters if it has some.
func (r *genericsReader) decl(params *ast.FieldList, typ ast.Expr) decl {
	w := declWriter{r: r}
	if params != nil {
		w.fields("", params, false)
	}
	w.write(typ)
	return decl{w.String(), w.refs}
}

// declWriter writes the text of a decl.
type declWriter struct {
	strings.Builder
	r    *genericsReader
	refs []declName
	iota int
	done map[*ast.Object]bool // the local declarations that the text has
}

func (w *declWriter) write(n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case nil:
			w.WriteString(") ")
			return false
		case *ast.ParenExpr:
			w.write(n.X)
			return false
		case *ast.Ident:
			w.ident(n)
			return false
		case *ast.BasicLit:
			w.WriteString(n.Value + " ")
			return false
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && strings.Contains(id.Name, `"`) {
				w.WriteString(id.Name)
				w.refs = append(w.refs, w.r.names(id, n.Sel.Name)...)
			} else {
				w.write(n.X)
			}
			w.WriteString("." + n.Sel.Name + " ")
			return false
		case *ast.StructType:
			w.fields("struct", n.Fields, true)
			return false
		case *ast.InterfaceType:
			if len(n.Methods.List) == 0 {
				w.WriteString(builtinTypes["any"] + " ")
			} else {
				w.fields("interface", n.Methods, true)
			}
			return false
		case *ast.FuncType:
			w.fields("func", n.Params, false)
			w.fields("", n.Results, false)
			return false
		case *ast.FuncLit:
			w.write(n.Type)
			return false
		case *ast.CompositeLit:
			// Its size is what matters.
			if n.Type == nil {
				return false
			}
			w.write(n.Type)
			if a, ok := n.Type.(*ast.ArrayType); ok {
				if _, ok := a.Len.(*ast.Ellipsis); ok {
					fmt.Fprintf(w, "%d ", len(n.Elts))
					for i, e := range n.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							fmt.Fprintf(w, "%d: ", i)
							w.write(kv.Key)
						}
					}
				}
			}
			return false
		case *ast.BinaryExpr:
			w.WriteString(n.Op.String())
		case *ast.UnaryExpr:
			w.WriteString(n.Op.String())
		case *ast.ChanType:
			fmt.Fprint(w, n.Dir)
		}
		fmt.Fprintf(w, "%T(", n)
		return true
	})
}

// fields writes the types in l, with the names and tags if they are a part of
// the type.
func (w *declWriter) fields(what string, l *ast.FieldList, named bool) {
	w.WriteString(what + "{ ")
	if l != nil {
		for _, f := range l.List {
			for i := range max(1, len(f.Names)) {
				if named && len(f.Names) > 0 {
					w.WriteString(f.Names[i].Name + " ")
				}
				w.write(f.Type)
				if f.Tag != nil {
					w.WriteString(f.Tag.Value)
				}
				w.WriteString("; ")
			}
		}
	}
	w.WriteString("} ")
}

func (w *declWriter) ident(id *ast.Ident) {
	if n, ok := w.r.params[id.Obj]; ok {
		fmt.Fprintf(w, "$%d ", n)
		return
	}
	name := id.Name
	if id.Obj == nil && !w.r.declared[name] {
		if name == "iota" {
			name = strconv.Itoa(w.iota)
		} else if b := builtinTypes[name]; b != "" {
			name = b
		}
	}
	w.WriteString(name + " ")
	w.refs = append(w.refs, w.r.names(id, id.Name)...)
	if id.Obj == nil || w.r.global[id.Obj] || w.done[id.Obj] {
		return
	}
	if w.done == nil {
		w.done = map[*ast.Object]bool{}
	}
	w.done[id.Obj] = true
	w.WriteString("= ")
	switch d := id.Obj.Decl.(type) {
	case *ast.TypeSpec:
		w.write(d.Type)
	case *ast.ValueSpec:
		w.value(d, slices.IndexFunc(d.Names, func(n *ast.Ident) bool { return n.Obj == id.Obj }))
	case *ast.Field:
		w.write(d.Type)
	case ast.Node:
		w.write(d)
	}
}

// value writes what the i-th constant or variable of s is.
func (w *declWriter) value(s *ast.ValueSpec, i int) {
	was := w.iota
	defer func() { w.iota = was }()
	c, constant := w.r.consts[s]
	if constant {
		s, w.iota = c.ValueSpec, c.iota
	}
	if s.Type != nil {
		w.write(s.Type)
	}
	switch {
	case s.Type != nil && !constant:
	case i < len(s.Values):
		w.write(s.Values[i])
	case len(s.Values) > 0: // var a, b = f()
		fmt.Fprintf(w, "%d ", i)
		w.write(s.Values[0])
	}
}

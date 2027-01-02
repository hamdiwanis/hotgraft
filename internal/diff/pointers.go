package diff

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Pointers are the names in a package's source whose address code takes: with
// & (true if of the variable itself, as in &x, and not only of a part of it),
// by slicing, or by calling a method, which may have a pointer receiver. It is
// found without types. So the names are those of variables, fields and packages
// alike, of this package and of others.
//
// "[x]" is there if the address of an element is taken, or of something in one,
// as in &x[i] or &x.list[i].f, unless x is declared inside a function.
//
// Whether x.m makes a pointer to x depends on whether m is a method: "x.m" is
// here for each one, and ".m" for each method the package declares.
//
// Three more things are here for what a name stands for. "=x": code assigns to
// it, or to a part of it or something it points to. "!x": code calls a method
// of it, or of a part of it. "~x": code copies it, or a part of it, to where it
// does not show what happens to the copy, such as an argument.
//
// For values that are computed again (steady.go) there is more. "@x": code
// copies x itself, not only a part. ":x": x is a key in a composite literal,
// which may be a field or a variable. "&x" and "<x" are the two kinds of "=x":
// code takes the address, or does something else. "*T": code assigns to what a
// pointer of type *T points to, and "*?" that it does so and the source does not
// tell T. It is "*[]" if T is a type parameter: then it is one of those with "[T",
// which Instances finds. And it is "*()f" if the pointer is what f returns, where
// f is not exported: "()f" says that there is such a function, or a variable or
// field that is one, and "()f*T" that it returns a *T. "type A=T" is an alias of T.
// "^x.m" and "^m" are "x.m" and "m" where nothing calls m: if it is a
// method, its value has a copy of x. "%x": a go statement calls x, or a method of
// it or of a part of it, so a goroutine goes on with what that was. "[:]x": code
// slices x, or a part of it, which makes a pointer if that is an array. "$x": code
// copies x, or a part of it, to where it may be when the function is over
// (outlives.go). "$2 x": that, or code may write to it by way of a variable of a
// function, for an element of an element of x; 0 is x itself. What methods do with
// a receiver is there too (addReceiver). "import weak" is there for that import, and
// "import runtime" if it has another name.
type Pointers map[string]bool

// PointersIn finds the Pointers in Go files.
func PointersIn(files []string) (Pointers, error) {
	p := Pointers{}
	fset := token.NewFileSet()
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return nil, err
		}
		scope := newScope(f)
		var path []ast.Node // to n, from the file
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				path = path[:len(path)-1]
				return true
			}
			path = append(path, n)
			if id, ok := n.(*ast.Ident); ok {
				how := changes(path)
				if how != "" {
					p[how+id.Name] = false
				}
				if more := copies(path, how); more != "" {
					p[more+id.Name] = false
				}
				scope.follow(id, func(g going) {
					if !g.writes {
						p["$"+id.Name] = false
					}
					p[levelKey(g.level)+id.Name] = false
				})
			}
			switch n := n.(type) {
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					p.add(n.X, true)
					p.addElement(n.X, f.Scope)
				}
			case *ast.SliceExpr:
				p.add(n.X, false)
				for _, id := range operands(n.X) {
					p["[:]"+id] = false
				}
			case *ast.CallExpr:
				if s, ok := n.Fun.(*ast.SelectorExpr); ok {
					p.add(s.X, false)
				}
			case *ast.SelectorExpr:
				value := isValue(path)
				if value {
					p["^"+n.Sel.Name] = false
				}
				add := func(x *ast.Ident) {
					p[x.Name+"."+n.Sel.Name] = false
					if value {
						p["^"+x.Name+"."+n.Sel.Name] = false
					}
				}
				for e := n.X; e != nil; {
					switch x := e.(type) {
					case *ast.Ident:
						add(x)
						e = nil
					case *ast.SelectorExpr:
						add(x.Sel)
						e = x.X
					case *ast.IndexExpr:
						e = x.X
					case *ast.ParenExpr:
						e = x.X
					case *ast.StarExpr:
						e = x.X
					default:
						e = nil
					}
				}
			case *ast.FuncDecl:
				if n.Recv != nil {
					p["."+n.Name.Name] = false
					p.addReceiver(n, scope)
				}
				p.addResult(n.Name, n.Type, path)
			case *ast.ImportSpec:
				if path := strings.Trim(n.Path.Value, "\"`"); path == "weak" || path == "runtime" && n.Name != nil {
					p["import "+path] = false
				}
			case *ast.TypeSpec:
				if of := named(n.Type); n.Assign.IsValid() && of != "" {
					p["type "+n.Name.Name+"="+of] = false
				}
			case *ast.Field:
				for _, name := range n.Names {
					p.addResult(name, n.Type, path)
				}
			case *ast.ValueSpec:
				for _, name := range n.Names {
					p.addResult(name, n.Type, path)
				}
			case *ast.AssignStmt:
				for i, e := range n.Lhs {
					var to ast.Expr
					if len(n.Rhs) == len(n.Lhs) {
						to = n.Rhs[i]
					}
					for _, t := range pointee(e, to, path) {
						p["*"+t] = false
					}
				}
			case *ast.IncDecStmt:
				for _, t := range pointee(n.X, nil, path) {
					p["*"+t] = false
				}
			case *ast.GoStmt:
				for _, name := range operands(n.Call.Fun) {
					p["%"+name] = false
				}
			}
			return true
		})
	}
	return p, nil
}

// changes returns how the identifier at the end of path is used: "=", "!" or "~"
// as in Pointers, or "" if it is only read.
func changes(path []ast.Node) string {
	e := path[len(path)-1].(ast.Expr)
	for i := len(path) - 2; i >= 0; i-- {
		switch n := path[i].(type) {
		case *ast.ParenExpr, *ast.StarExpr:
		case *ast.SelectorExpr:
			// x.Sel of a package, or a field or method of x.
		case *ast.IndexExpr:
			if n.X != e {
				return ""
			}
		case *ast.CallExpr:
			if n.Fun == e {
				if _, ok := e.(*ast.SelectorExpr); ok {
					return "!"
				}
				return ""
			}
			if f, ok := n.Fun.(*ast.Ident); ok {
				switch f.Name {
				case "len", "cap":
					return ""
				case "delete", "clear", "copy", "append":
					if n.Args[0] == e { // the others are copied
						return "="
					}
				}
			}
			return "~"
		case *ast.AssignStmt:
			switch {
			case !slices.Contains(n.Lhs, e):
				return "~"
			case n.Tok == token.DEFINE:
				return "" // declares another one of this name
			}
			return "="
		case *ast.IncDecStmt:
			return "="
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				return "="
			}
			return ""
		case *ast.BinaryExpr, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.Field, *ast.FuncDecl, *ast.FuncType, *ast.LabeledStmt, *ast.BranchStmt, *ast.File, *ast.ImportSpec, *ast.TypeSpec:
			return ""
		case *ast.ValueSpec:
			if id, ok := e.(*ast.Ident); ok && slices.Contains(n.Names, id) || n.Type == e {
				return ""
			}
			return "~"
		case *ast.RangeStmt:
			if (n.Key == e || n.Value == e) && n.Tok == token.ASSIGN {
				return "="
			}
			return "~"
		default:
			return "~"
		}
		e = path[i].(ast.Expr)
	}
	return ""
}

// copies returns "@", ":", "&" or "<", as in Pointers, for the identifier at the
// end of path, or "" if it is none of these. how is what changes said.
func copies(path []ast.Node, how string) string {
	e := path[len(path)-1].(ast.Expr)
	if how == "=" {
		for i := len(path) - 2; i >= 0; i-- {
			switch n := path[i].(type) {
			case *ast.ParenExpr, *ast.StarExpr, *ast.SelectorExpr, *ast.IndexExpr:
				continue
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					return "&"
				}
			}
			break
		}
		return "<"
	}
	for i := len(path) - 2; i >= 0; i-- {
		switch n := path[i].(type) {
		case *ast.ParenExpr:
		case *ast.SelectorExpr:
			if n.X == e {
				return ""
			}
		case *ast.IndexExpr:
			if n.X == e {
				return ""
			}
			return "@"
		case *ast.KeyValueExpr:
			if n.Key == e {
				return ":"
			}
			return "@"
		case *ast.CallExpr:
			if n.Fun == e || reads(n.Fun, path[0].(*ast.File)) {
				return ""
			}
			return "@"
		case *ast.ReturnStmt, *ast.CompositeLit, *ast.SliceExpr, *ast.TypeAssertExpr, *ast.SendStmt:
			return "@"
		case *ast.AssignStmt:
			if slices.Contains(n.Rhs, e) {
				return "@"
			}
			return ""
		case *ast.ValueSpec:
			if slices.Contains(n.Values, e) {
				return "@"
			}
			return ""
		case *ast.StarExpr, *ast.RangeStmt:
			return "" // a part
		default:
			if how == "~" {
				return "@"
			}
			return ""
		}
		e = path[i].(ast.Expr)
	}
	return ""
}

// reads reports whether fun, which is called in file, only reads its arguments
// and keeps none of them.
func reads(fun ast.Expr, file *ast.File) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Obj == nil && (f.Name == "len" || f.Name == "cap")
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok && pkg.Obj == nil {
			return matches(readers[importedAs(file, pkg.Name)], f.Sel.Name)
		}
	}
	return false
}

// importedAs returns the path of the package that file has under a name, as far
// as it is one of the standard library.
func importedAs(file *ast.File, name string) string {
	for _, i := range file.Imports {
		path := strings.Trim(i.Path.Value, "\"`")
		if i.Name != nil && i.Name.Name == name || i.Name == nil && path[strings.LastIndexByte(path, '/')+1:] == name {
			return path
		}
	}
	return ""
}

// readers are such functions, by the path of their package. What they return
// has at most elements of their arguments. It is not an iterator: that has them
// until something uses it up.
var readers = map[string][]string{
	"errors":  {"Is"},
	"fmt":     {"Print*", "Sprint*", "Fprint*"},
	"maps":    {"Clone", "Equal", "EqualFunc"},
	"slices":  {"BinarySearch*", "Clone", "Concat", "Contains*", "Equal*", "Index*", "Max*", "Min*"},
	"strings": anything,
}

// operands returns the names in e, which is called: f in f(), and x, y and m in
// x.y[i].m().
func operands(e ast.Expr) (names []string) {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return append(names, x.Name)
		case *ast.SelectorExpr:
			names, e = append(names, x.Sel.Name), x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.CallExpr:
			e = x.Fun
		default:
			return names
		}
	}
}

// isValue reports whether the selector at the end of path may be the value of a
// method: nothing calls it, or selects something of it.
func isValue(path []ast.Node) bool {
	e := path[len(path)-1].(ast.Expr)
	for i := len(path) - 2; i >= 0; i-- {
		switch n := path[i].(type) {
		case *ast.ParenExpr:
			e = n
		case *ast.CallExpr:
			return n.Fun != e
		case *ast.SelectorExpr:
			return false
		default:
			return true
		}
	}
	return true
}

// pointee returns the names of the types that *x may have if e, which to is
// assigned to, is that, or "?" if the source does not tell. It returns none if e
// is something else, or *x is no struct and no type with a name. path leads to e.
func pointee(e, to ast.Expr, path []ast.Node) []string {
	star, ok := ast.Unparen(e).(*ast.StarExpr)
	if !ok {
		return nil
	}
	switch v := to.(type) {
	case *ast.BasicLit:
		return nil
	case *ast.Ident:
		if v.Obj == nil && (v.Name == "true" || v.Name == "false" || v.Name == "nil") {
			return nil
		}
	case *ast.CompositeLit:
		if name := named(v.Type); name != "" {
			return append(slices.DeleteFunc(pointsTo(star.X, path, 0), func(t string) bool { return t == "?" }), name)
		}
	}
	return pointsTo(star.X, path, 0)
}

// pointsTo returns what pointee does for what the pointer x points to.
func pointsTo(x ast.Expr, path []ast.Node, depth int) []string {
	unknown := []string{"?"}
	if depth > 10 {
		return unknown
	}
	switch x := ast.Unparen(x).(type) {
	case *ast.SelectorExpr, *ast.IndexExpr:
		return nil // changes has the name: what has the pointer is not as it was
	case *ast.UnaryExpr:
		return nil // the same
	case *ast.CallExpr:
		if f, ok := x.Fun.(*ast.Ident); ok && f.Name == "new" && f.Obj == nil && len(x.Args) == 1 {
			return nil // nothing else has it yet
		}
		if t, ok := ast.Unparen(x.Fun).(*ast.StarExpr); ok && len(x.Args) == 1 { // a conversion
			return append(pointsTo(x.Args[0], path, depth+1), named(t.X))
		}
		switch f := ast.Unparen(x.Fun).(type) {
		case *ast.Ident:
			if !f.IsExported() && (f.Obj == nil || f.Obj.Kind == ast.Fun) {
				return []string{"()" + f.Name}
			}
		case *ast.SelectorExpr:
			if !f.Sel.IsExported() {
				return []string{"()" + f.Sel.Name}
			}
		}
	case *ast.TypeAssertExpr:
		if x.Type != nil {
			return pointeeOf(x.Type, path)
		}
	case *ast.Ident:
		if x.Obj == nil {
			return nil // a variable of the package, in another file
		}
		switch d := x.Obj.Decl.(type) {
		case *ast.Field:
			return pointeeOf(d.Type, path)
		case *ast.ValueSpec:
			if d.Type != nil {
				return pointeeOf(d.Type, path)
			}
			for i, n := range d.Names {
				if n.Name == x.Name && len(d.Values) == len(d.Names) {
					return pointsTo(d.Values[i], path, depth+1)
				}
			}
		case *ast.AssignStmt:
			if a, ok := ast.Unparen(d.Rhs[0]).(*ast.TypeAssertExpr); ok && len(d.Rhs) == 1 {
				if l, ok := d.Lhs[0].(*ast.Ident); !ok || l.Name != x.Name {
					return unknown
				} else if a.Type != nil {
					return pointeeOf(a.Type, path)
				}
				return caseOf(d, path)
			}
			for i, l := range d.Lhs {
				if l, ok := l.(*ast.Ident); ok && l.Name == x.Name && len(d.Rhs) == len(d.Lhs) {
					if r, ok := d.Rhs[i].(*ast.Ident); ok && r.Obj == x.Obj {
						return unknown
					}
					return pointsTo(d.Rhs[i], path, depth+1)
				}
			}
		}
	}
	return unknown
}

// caseOf returns what pointee does for the variable that a type switch declares
// with d, in the case that path goes through.
func caseOf(d *ast.AssignStmt, path []ast.Node) []string {
	for i, n := range path {
		if n, ok := n.(*ast.TypeSwitchStmt); ok && n.Assign == d && i+2 < len(path) {
			if c, ok := path[i+2].(*ast.CaseClause); ok && len(c.List) == 1 {
				return pointeeOf(c.List[0], path)
			}
		}
	}
	return []string{"?"}
}

// pointeeOf returns what pointee does for a pointer of type t, which is on path.
func pointeeOf(t ast.Expr, path []ast.Node) []string {
	if isParam(t, path) {
		return []string{"[]"}
	}
	if star, ok := ast.Unparen(t).(*ast.StarExpr); ok {
		if isParam(star.X, path) {
			return []string{"[]"}
		}
		if name := named(star.X); name != "" {
			return []string{name}
		}
		return nil
	}
	return []string{"?"} // a type with a name
}

// isParam reports whether t is a type parameter of the function that path goes
// through.
func isParam(t ast.Expr, path []ast.Node) bool {
	id, ok := ast.Unparen(t).(*ast.Ident)
	if !ok {
		return false
	}
	if id.Obj != nil {
		_, field := id.Obj.Decl.(*ast.Field)
		return field && id.Obj.Kind == ast.Typ
	}
	// The parser doesn't resolve those of a receiver.
	for _, n := range path {
		f, ok := n.(*ast.FuncDecl)
		if !ok || f.Recv.NumFields() != 1 {
			continue
		}
		r := f.Recv.List[0].Type
		if star, ok := ast.Unparen(r).(*ast.StarExpr); ok {
			r = star.X
		}
		var params []ast.Expr
		switch r := ast.Unparen(r).(type) {
		case *ast.IndexExpr:
			params = []ast.Expr{r.Index}
		case *ast.IndexListExpr:
			params = r.Indices
		}
		return slices.ContainsFunc(params, func(e ast.Expr) bool { p, ok := e.(*ast.Ident); return ok && p.Name == id.Name })
	}
	return false
}

// addResult adds what a function, or a variable or field of type t, returns.
func (p Pointers) addResult(name *ast.Ident, t ast.Expr, path []ast.Node) {
	f, ok := t.(*ast.FuncType)
	if !ok || name.IsExported() || f.Results.NumFields() != 1 {
		return
	}
	p["()"+name.Name] = false
	r := f.Results.List[0].Type
	if _, ok := ast.Unparen(r).(*ast.StarExpr); ok || isParam(r, path) {
		for _, t := range pointeeOf(r, path) {
			p["()"+name.Name+"*"+t] = false
		}
	} else if named(r) != "" {
		p["()"+name.Name+"*?"] = false // can be a pointer
	}
}

// Instances returns "[T" for each type that the code in an object file uses
// generic code with, or that is a part of one.
func Instances(file, pkgPath string) (Pointers, error) {
	syms, err := readSymbols(file, pkgPath)
	if err != nil {
		return nil, err
	}
	p := Pointers{}
	for name := range syms {
		_, args, ok := strings.Cut(name, "[")
		if !ok || strings.HasPrefix(name, "go:") || strings.HasPrefix(name, "type:") {
			continue // no code, or that has the same
		}
		for _, t := range strings.FieldsFunc(args, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			p["["+t] = false
		}
	}
	return p, nil
}

// assigned reports whether code may assign to what a pointer to a struct type of
// that name points to.
func (p Pointers) assigned(name string) bool {
	names, calls := []string{name}, []string{}
	for k := range p {
		if f, ok := strings.CutPrefix(k, "*()"); ok {
			calls = append(calls, f)
		}
	}
	for i := 0; i < len(names); i++ {
		for k := range p {
			alias, of, _ := strings.Cut(strings.TrimPrefix(k, "type "), "=")
			if of == names[i] && strings.HasPrefix(k, "type ") && !slices.Contains(names, alias) {
				names = append(names, alias)
			}
		}
	}
	return slices.ContainsFunc(names, func(name string) bool {
		to := func(how string) bool {
			return p.has(how+name) || p.has(how+"?") || p.has(how+"[]") && p.has("["+name)
		}
		return to("*") || slices.ContainsFunc(calls, func(f string) bool { return !p.has("()"+f) || to("()"+f+"*") })
	})
}

// Generic reports whether Instances has to be there as well.
func (p Pointers) Generic() bool {
	return p.has("*[]") || slices.ContainsFunc(slices.Collect(maps.Keys(p)), func(k string) bool { return strings.HasPrefix(k, "()") && strings.HasSuffix(k, "*[]") })
}

// named returns the name of a type, without its package, "" if it has none.
func named(t ast.Expr) string {
	for {
		switch n := t.(type) {
		case *ast.Ident:
			return n.Name
		case *ast.SelectorExpr:
			return n.Sel.Name
		case *ast.IndexExpr:
			t = n.X
		case *ast.IndexListExpr:
			t = n.X
		case *ast.ParenExpr:
			t = n.X
		default:
			return ""
		}
	}
}

// add adds the names in e, an operand whose address is taken. itself is
// whether that is the address of what the last name stands for.
func (p Pointers) add(e ast.Expr, itself bool) {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.Ident:
			p[x.Name] = p[x.Name] || itself
			return
		case *ast.SelectorExpr:
			p[x.Sel.Name] = p[x.Sel.Name] || itself
			e, itself = x.X, false
		case *ast.IndexExpr:
			e, itself = x.X, false
		default:
			return
		}
	}
}

// addElement adds the names in e, an operand of &, that an index comes after.
func (p Pointers) addElement(e ast.Expr, file *ast.Scope) {
	var names []string
	for indexed := false; e != nil; {
		name := ""
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e, indexed = x.X, true
		case *ast.SelectorExpr:
			name, e = x.Sel.Name, x.X
		case *ast.Ident:
			if x.Obj != nil && file.Lookup(x.Name) != x.Obj {
				return // of the function
			}
			name, e = x.Name, nil
		default:
			e = nil
		}
		if indexed && name != "" {
			names = append(names, name)
		}
	}
	for _, name := range names {
		p["["+name+"]"] = false
	}
}

// Merge adds those of q.
func (p Pointers) Merge(q Pointers) {
	for name, itself := range q {
		p[name] = p[name] || itself
	}
}

// ToElement reports whether code with these pointers may have one to an element
// of a slice in v.
func (p Pointers) ToElement(v Value) bool {
	_, ok := p["["+v.Name[strings.LastIndexByte(v.Name, '.')+1:]+"]"]
	return ok
}

// To reports whether code with these pointers may have one into the variable
// of v.
func (p Pointers) To(v Value) bool {
	name := v.Name[strings.LastIndexByte(v.Name, '.')+1:]
	itself, ok := p[name]
	if strings.HasPrefix(v.typ, "type:[]") || strings.HasPrefix(v.typ, "type:*") || v.typ == "type:string" {
		// It has no parts and no methods of its own: an element or a field is
		// in the memory that it points to.
		return itself
	}
	for sel := range p {
		if m, of := strings.CutPrefix(sel, name+"."); of {
			_, method := p["."+m]
			ok = ok || method
		}
	}
	return ok
}

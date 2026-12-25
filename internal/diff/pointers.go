package diff

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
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
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					p.add(n.X, true)
					p.addElement(n.X, f.Scope)
				}
			case *ast.SliceExpr:
				p.add(n.X, false)
			case *ast.CallExpr:
				if s, ok := n.Fun.(*ast.SelectorExpr); ok {
					p.add(s.X, false)
				}
			case *ast.SelectorExpr:
				for e := n.X; e != nil; {
					switch x := e.(type) {
					case *ast.Ident:
						p[x.Name+"."+n.Sel.Name] = false
						e = nil
					case *ast.SelectorExpr:
						p[x.Sel.Name+"."+n.Sel.Name] = false
						e = x.X
					case *ast.IndexExpr:
						e = x.X
					case *ast.ParenExpr:
						e = x.X
					default:
						e = nil
					}
				}
			case *ast.FuncDecl:
				if n.Recv != nil {
					p["."+n.Name.Name] = false
				}
			}
			return true
		})
	}
	return p, nil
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

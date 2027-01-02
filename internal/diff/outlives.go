package diff

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"
)

// Some copies can't be found in the memory of the program: a function that has
// captured nothing, or the address of a variable, is the same wherever it is. So
// the source has to tell whether code keeps one. Here that goes further than
// what a name is used for: if code takes a part of a table into a variable of the
// function and only calls or reads that, the copy is gone when the function is.

// scope knows how the nodes of a file are nested, and where the variables in it
// are used.
type scope struct {
	file   *ast.File
	parent map[ast.Node]ast.Node
	uses   map[*ast.Object][]*ast.Ident
	goes   map[*ast.Object]bool // what local said
}

func newScope(file *ast.File) *scope {
	s := &scope{file: file, parent: map[ast.Node]ast.Node{}, uses: map[*ast.Object][]*ast.Ident{}, goes: map[*ast.Object]bool{}}
	var path []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return true
		}
		if len(path) > 0 {
			s.parent[n] = path[len(path)-1]
		}
		path = append(path, n)
		if id, ok := n.(*ast.Ident); ok && s.isLocal(id) {
			s.uses[id.Obj] = append(s.uses[id.Obj], id)
		}
		return true
	})
	return s
}

// isLocal reports whether id is something that a function declares.
func (s *scope) isLocal(id *ast.Ident) bool {
	return id.Obj != nil && s.file.Scope.Lookup(id.Name) != id.Obj
}

// outlives reports whether code copies what the name id stands for, or a part of
// it, to where it can be when the function is over. The name of a variable of a
// function never counts: what it is a copy of does.
func (s *scope) outlives(id *ast.Ident) bool {
	if s.isLocal(id) {
		return false
	}
	switch p := s.parent[id].(type) {
	case *ast.SelectorExpr:
		if p.Sel == id {
			return s.goesOn(p)
		}
	case *ast.KeyValueExpr:
		if p.Key == id {
			lit, ok := s.parent[p].(*ast.CompositeLit)
			if !ok {
				return true
			}
			_, isMap := lit.Type.(*ast.MapType)
			return isMap // if not, it is a field most of the time
		}
	case *ast.ValueSpec:
		if slices.Contains(p.Names, id) {
			return false
		}
	case *ast.FuncDecl, *ast.File, *ast.ImportSpec, *ast.LabeledStmt, *ast.BranchStmt:
		return false
	}
	return s.goesOn(id)
}

// goesOn is outlives for the value of e.
func (s *scope) goesOn(e ast.Expr) bool {
	for {
		switch p := s.parent[e].(type) {
		case *ast.ParenExpr, *ast.StarExpr:
			e = p.(ast.Expr)
		case *ast.Field, *ast.TypeSpec, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.Ellipsis:
			return false // a type, which can have the name of a field
		case *ast.CompositeLit:
			return p.Type != e
		case *ast.TypeAssertExpr:
			if p.Type == e {
				return false
			}
			e = p
		case *ast.IndexExpr:
			if p.X != e { // m[x] = y puts x into m
				set, ok := s.parent[p].(*ast.AssignStmt)
				return ok && slices.Contains(set.Lhs, ast.Expr(p))
			}
			e = p
		case *ast.SliceExpr:
			if p.X != e {
				return false
			}
			e = p
		case *ast.SelectorExpr:
			return false // the field has its turn
		case *ast.CallExpr:
			if p.Fun == e {
				_, started := s.parent[p].(*ast.GoStmt)
				return started
			}
			if !reads(p.Fun, s.file) {
				return true
			}
			if sel, ok := p.Fun.(*ast.SelectorExpr); !ok || !slices.Contains([]string{"slices", "maps"}, importedAs(s.file, sel.X.(*ast.Ident).Name)) {
				return false
			}
			e = p // the result can have elements of it
		case *ast.BinaryExpr, *ast.ExprStmt, *ast.IncDecStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.CaseClause:
			return false
		case *ast.UnaryExpr:
			return p.Op == token.AND
		case *ast.AssignStmt:
			i := slices.Index(p.Rhs, e)
			switch {
			case i < 0, p.Tok != token.ASSIGN && p.Tok != token.DEFINE:
				return false
			case len(p.Rhs) == len(p.Lhs):
				return s.into(p.Lhs[i])
			}
			if _, ok := e.(*ast.IndexExpr); ok {
				return s.into(p.Lhs[0]) // the other is whether it is there
			}
			return slices.ContainsFunc(p.Lhs, s.into)
		case *ast.ValueSpec:
			if p.Type == e {
				return false
			}
			return slices.ContainsFunc(p.Names, func(id *ast.Ident) bool { return s.into(id) })
		case *ast.RangeStmt:
			// The key is an index most of the time. That of a map counts as copied
			// (steady.part).
			return p.X == e && p.Value != nil && s.into(p.Value)
		default:
			return true
		}
	}
}

// into is outlives for what is assigned to e.
func (s *scope) into(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return true
	}
	if id.Name == "_" {
		return false
	}
	if !s.isLocal(id) {
		return true
	}
	if _, param := id.Obj.Decl.(*ast.Field); param {
		return true // or a result
	}
	if goes, ok := s.goes[id.Obj]; ok {
		return goes
	}
	s.goes[id.Obj] = false // for what is assigned to itself
	in := s.function(id)
	goes := slices.ContainsFunc(s.uses[id.Obj], func(use *ast.Ident) bool {
		return s.function(use) != in || s.goesOn(use)
	})
	s.goes[id.Obj] = goes
	return goes
}

// function returns the function that n is in.
func (s *scope) function(n ast.Node) ast.Node {
	for n != nil {
		switch n.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			return n
		}
		n = s.parent[n]
	}
	return nil
}

// addReceiver adds what a method does with its receiver, for a type that is a
// map or a slice: one that is a struct has fields with names. "recv T.m" is
// there if the receiver was looked at. "writes T.m": the method may change it,
// or keep it. "parts T.m": it takes elements out. "calls T.m=n": it calls the
// method n of it.
func (p Pointers) addReceiver(f *ast.FuncDecl, s *scope) {
	if f.Recv.NumFields() != 1 {
		return
	}
	t := named(f.Recv.List[0].Type)
	if t == "" || f.Body == nil {
		return // a pointer, or nobody knows
	}
	name := t + "." + f.Name.Name
	p["recv "+name] = false
	if len(f.Recv.List[0].Names) == 0 {
		return
	}
	for _, id := range s.uses[f.Recv.List[0].Names[0].Obj] {
		if id != f.Recv.List[0].Names[0] {
			if how := s.receives(id); how != "" {
				p[how+name+s.callee(id, how)] = false
			}
		}
	}
}

// callee returns the end of the key if how is "calls ".
func (s *scope) callee(id *ast.Ident, how string) string {
	if sel, ok := s.parent[id].(*ast.SelectorExpr); ok && how == "calls " {
		return "=" + sel.Sel.Name
	}
	return ""
}

// receives returns what addReceiver adds for one use of the receiver, "" if it is
// only read.
func (s *scope) receives(e ast.Expr) string {
	const writes, parts, calls = "writes ", "parts ", "calls "
	for elem := false; ; {
		switch p := s.parent[e].(type) {
		case *ast.ParenExpr:
			e = p
		case *ast.IndexExpr:
			if p.X != e {
				return parts
			}
			e, elem = p, true
		case *ast.SelectorExpr:
			if !elem {
				if c, ok := s.parent[p].(*ast.CallExpr); ok && c.Fun == p {
					return calls
				}
				return writes
			}
			e = p
		case *ast.AssignStmt:
			if !elem || !slices.Contains(p.Rhs, e) {
				return writes
			}
			return parts
		case *ast.RangeStmt:
			if p.X != e {
				return writes
			}
			return parts
		case *ast.BinaryExpr, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause:
			return ""
		case *ast.CallExpr:
			switch {
			case p.Fun == e:
				if _, ok := e.(*ast.IndexExpr); ok {
					return parts
				}
				return writes // it can be a method of an element, or of a field
			case elem:
				if f, ok := p.Fun.(*ast.Ident); ok && slices.Contains([]string{"append", "copy", "clear", "delete"}, f.Name) && p.Args[0] == e {
					return writes
				}
				return parts
			case !reads(p.Fun, s.file):
				return writes
			}
			if _, ok := p.Fun.(*ast.Ident); ok {
				return "" // its length
			}
			return parts
		case *ast.UnaryExpr:
			if p.Op == token.AND {
				return writes
			}
			return ""
		case *ast.ReturnStmt, *ast.KeyValueExpr, *ast.CompositeLit, *ast.ValueSpec, *ast.SendStmt, *ast.ExprStmt:
			if !elem {
				return writes
			}
			return parts
		default:
			return writes
		}
	}
}

// writes reports whether the method m of a map or slice type with the name t may
// change what the receiver is, or keep it, and whether it takes elements out.
func (p Pointers) writes(t, m string) (writes, parts bool) {
	todo := []string{m}
	for i := 0; i < len(todo); i++ {
		name := t + "." + todo[i]
		if !p.has("recv "+name) || p.has("writes "+name) {
			return true, true
		}
		parts = parts || p.has("parts "+name)
		for k := range p {
			if n, ok := strings.CutPrefix(k, "calls "+name+"="); ok && !slices.Contains(todo, n) {
				todo = append(todo, n)
			}
		}
	}
	return false, parts
}

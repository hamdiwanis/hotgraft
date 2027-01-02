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
// function and only calls or reads that, the copy is gone when the function is. If
// not, or if the function writes to a part that is a map or a slice, that counts.

// scope knows how the nodes of a file are nested, and where the variables in it
// are used.
type scope struct {
	file   *ast.File
	parent map[ast.Node]ast.Node
	uses   map[*ast.Object][]*ast.Ident
	goes   map[*ast.Object]map[going]bool // what local said
	busy   []*ast.Object                  // those that local is looking at
}

// going is something that code does with a value other than to read it.
type going struct {
	// level is 1 for an element of the value, 2 for an element of that, and so on
	// up to levels, which stands for the others too.
	level int
	// writes is set if code may write to what is there, by way of a variable of
	// the function that has it. If not, it is copied to where it can be when the
	// function is over.
	writes bool
}

const levels = 5

func newScope(file *ast.File) *scope {
	s := &scope{file: file, parent: map[ast.Node]ast.Node{}, uses: map[*ast.Object][]*ast.Ident{}, goes: map[*ast.Object]map[going]bool{}}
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

// follow calls add for what code does with what the name id stands for, or with
// elements of it. The name of a variable of a function never counts: what it is a
// copy of does.
func (s *scope) follow(id *ast.Ident, add func(going)) {
	if s.isLocal(id) {
		return
	}
	switch p := s.parent[id].(type) {
	case *ast.SelectorExpr:
		if p.Sel == id {
			s.goesOn(p, 0, nil, add)
			return
		}
	case *ast.KeyValueExpr:
		if p.Key == id {
			if lit, ok := s.parent[p].(*ast.CompositeLit); ok {
				if _, isMap := lit.Type.(*ast.MapType); !isMap {
					return // a field most of the time
				}
			}
			add(going{})
			return
		}
	case *ast.ValueSpec:
		if slices.Contains(p.Names, id) {
			return
		}
	case *ast.FuncDecl, *ast.File, *ast.ImportSpec, *ast.LabeledStmt, *ast.BranchStmt:
		return
	}
	s.goesOn(id, 0, nil, add)
}

// goesOn is follow for the value of e, which is at a level. from is the variable
// of a function that it comes from, nil if code has it from where it is.
func (s *scope) goesOn(e ast.Expr, level int, from *ast.Object, add func(going)) {
	kept := func() { add(going{level: level}) }
	writes := func() { // to what e is in, or to e
		if from != nil {
			add(going{level, true})
			add(going{max(0, level-1), true})
		}
	}
	_, name := e.(*ast.Ident)
	for {
		p := s.parent[e]
		if _, ok := p.(*ast.ParenExpr); !ok && s.isTarget(e, p) {
			if !name {
				writes()
			}
			return
		}
		switch p := p.(type) {
		case *ast.ParenExpr:
			e = p
		case *ast.StarExpr:
			e, name = p, false
		case *ast.Field, *ast.TypeSpec, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.Ellipsis:
			return // a type, which can have the name of a field
		case *ast.CompositeLit:
			if p.Type != e {
				kept()
			}
			return
		case *ast.TypeAssertExpr:
			if p.Type == e {
				return
			}
			e = p
		case *ast.IndexExpr:
			if p.X != e { // m[x] = y puts x into m
				if set, ok := s.parent[p].(*ast.AssignStmt); ok && slices.Contains(set.Lhs, ast.Expr(p)) {
					kept()
				}
				return
			}
			e, name, level = p, false, min(level+1, levels)
		case *ast.SliceExpr:
			if p.X != e {
				return
			}
			e, name = p, false
		case *ast.SelectorExpr:
			// The field has its turn with its own name. But assigning to one, or
			// calling a method, can write to this.
			for e = p; ; e = s.parent[e].(ast.Expr) {
				switch q := s.parent[e].(type) {
				case *ast.ParenExpr, *ast.SelectorExpr:
					continue
				case *ast.IndexExpr:
					if q.X == e {
						continue
					}
				case *ast.SliceExpr:
					writes()
				case *ast.UnaryExpr:
					if q.Op == token.AND {
						writes()
					}
				case *ast.CallExpr:
					if q.Fun == e {
						writes()
					}
				default:
					if s.isTarget(e, q) {
						writes()
					}
				}
				return
			}
		case *ast.CallExpr:
			if p.Fun == e {
				if _, started := s.parent[p].(*ast.GoStmt); started {
					kept()
				}
				return
			}
			if !reads(p.Fun, s.file) {
				kept()
				return
			}
			if sel, ok := p.Fun.(*ast.SelectorExpr); !ok || !slices.Contains([]string{"slices", "maps"}, importedAs(s.file, sel.X.(*ast.Ident).Name)) {
				return
			}
			e, name = p, false // the result can have elements of it
		case *ast.BinaryExpr, *ast.ExprStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.CaseClause:
			return
		case *ast.UnaryExpr:
			if p.Op == token.AND {
				kept()
			}
			return
		case *ast.AssignStmt:
			i := slices.Index(p.Rhs, e)
			if p.Tok != token.ASSIGN && p.Tok != token.DEFINE {
				return // s += x
			}
			if len(p.Rhs) == len(p.Lhs) {
				s.into(p.Lhs[i], level, add)
				return
			}
			s.into(p.Lhs[0], level, add)
			if _, ok := e.(*ast.IndexExpr); !ok { // or it is whether it is there
				for _, l := range p.Lhs[1:] {
					s.into(l, level, add)
				}
			}
			return
		case *ast.ValueSpec:
			if p.Type != e {
				for _, id := range p.Names {
					s.into(id, level, add)
				}
			}
			return
		case *ast.RangeStmt:
			// The key is an index most of the time. That of a map counts as copied
			// (steady.part).
			if p.X == e && p.Value != nil {
				s.into(p.Value, min(level+1, levels), add)
			}
			return
		default:
			kept()
			return
		}
	}
}

// isTarget reports whether the statement p assigns to e.
func (s *scope) isTarget(e ast.Expr, p ast.Node) bool {
	switch p := p.(type) {
	case *ast.AssignStmt:
		return slices.Contains(p.Lhs, e)
	case *ast.IncDecStmt:
		return true
	case *ast.RangeStmt:
		return p.X != e
	}
	return false
}

// into is goesOn for what is assigned to e.
func (s *scope) into(e ast.Expr, level int, add func(going)) {
	id, ok := e.(*ast.Ident)
	if ok && id.Name == "_" {
		return
	}
	if !ok || !s.isLocal(id) {
		add(going{level: level})
		return
	}
	if _, param := id.Obj.Decl.(*ast.Field); param {
		add(going{level: level}) // or a result
		return
	}
	for g := range s.local(id) {
		add(going{min(level+g.level, levels), g.writes})
	}
}

// local returns what code does with what is in the variable id of a function.
func (s *scope) local(id *ast.Ident) map[going]bool {
	if goes, ok := s.goes[id.Obj]; ok {
		return goes
	}
	if i := slices.Index(s.busy, id.Obj); i >= 0 {
		// It is assigned to itself, as in l = l[1:] or m = m["next"], so that what
		// code does with it is done with any element.
		goes := map[going]bool{}
		for l := range levels + 1 {
			goes[going{l, true}] = true
		}
		if i < len(s.busy)-1 {
			goes[going{}] = true // by way of others, which are not done yet
		}
		return goes
	}
	s.busy = append(s.busy, id.Obj)
	goes, in := map[going]bool{}, s.function(id)
	for _, use := range s.uses[id.Obj] {
		if s.function(use) != in {
			goes[going{}] = true
			continue
		}
		s.goesOn(use, 0, id.Obj, func(g going) { goes[g] = true })
	}
	s.busy = s.busy[:len(s.busy)-1]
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

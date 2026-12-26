package diff

import (
	"go/ast"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Leaks says where the parameters of functions go, as the compiler tells their
// callers. The functions are named like symbols, without the package: F,
// (*T).M.
type Leaks struct {
	// Funcs has the functions that the package declares, except generic ones.
	// Nothing is known about one that is not in it, and if it is nil, the
	// compiler gave no report.
	//
	// Function literals are in it by position, as in Captures, if the compiler
	// may know which one a call calls. It does not say more about those.
	Funcs map[string][]Leak
	// Generic has the generic ones, with [] for all type arguments, and
	// Instances what the compiler says about those that it made for the
	// package, also of other packages' functions: it compiles them anew in
	// each package. One that is not in it keeps nothing.
	Generic   map[string]Generic
	Instances map[string][]Flow
}

// Leak is one place a parameter goes.
type Leak struct {
	Param  int    // its number; the receiver, if there is one, is the first
	Name   string // of the parameter
	To     string // heap, call, the number of a result, or "" if that is unknown
	Derefs int    // 0 for the parameter itself, 1 for what it points to, ...
	Maybe  bool   `json:",omitempty"` // it may also not go there
}

const (
	heap = "heap" // kept
	call = "call" // called, and what it returns used
)

// weaker returns a leak that callers compiled against old do not expect.
func weaker(old, now []Leak) *Leak {
	for i, l := range now {
		if l.To == "" || !slices.ContainsFunc(old, func(o Leak) bool {
			return !o.Maybe && o.Param == l.Param && (o.To == l.To || o.To == heap) && o.Derefs <= l.Derefs
		}) {
			return &now[i]
		}
	}
	return nil
}

var leakReport = regexp.MustCompile(`^(.+?:\d+:\d+): (?:` +
	`parameter (\S+) leaks to (\{.+?\}|[^{ ]+) for (.+) with derefs=(\d+):|` +
	`(\S+) escapes to heap in (.+):|` +
	`(moved to heap): \S+|` +
	`calls param: \S+ derefs=(\d+))$`)

// leakReports is what the compiler says about parameters.
type leakReports struct {
	flows     map[string][]Leak // by the parameter's position; To names a variable
	moved     map[string]bool   // positions of the variables that are on the heap
	instances map[string][]Flow // of generic functions, by name
}

func (r *leakReports) add(line string) {
	m := leakReport.FindStringSubmatch(line)
	if m == nil {
		return
	}
	if r.flows == nil {
		r.flows, r.moved, r.instances = map[string][]Leak{}, map[string]bool{}, map[string][]Flow{}
	}
	pos := filepath.ToSlash(m[1])
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	switch {
	case m[2] != "" && strings.Contains(m[4], "["):
		r.instance(m[4], pos, m[2], m[3], number(m[5]))
	case m[2] != "":
		r.flows[pos] = append(r.flows[pos], Leak{To: m[3], Derefs: number(m[5])})
	case m[6] != "":
		if strings.Contains(m[7], "[") {
			r.instance(m[7], pos, m[6], "", 0)
		}
	case m[8] != "":
		r.moved[pos] = true
	default:
		r.flows[pos] = append(r.flows[pos], Leak{To: call, Derefs: number(m[9])})
	}
}

// add describes the functions in a source file.
func (l Leaks) add(s *sourceFile, reports leakReports) {
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			switch name, generic := symbolName(fd); {
			case name == "":
			case generic:
				l.Generic[name] = s.genericFunc(fd)
			default:
				l.Funcs[name] = s.leaks(fd, reports)
			}
		}
	}
	s.called(func(lit *ast.FuncLit) {
		p := s.fset.Position(lit.Pos())
		l.Funcs[filepath.ToSlash(p.Filename)+":"+strconv.Itoa(p.Line)] = nil
	})
}

// symbolName returns the name of a function's symbol without its package, with
// [] in place of the type arguments if it is generic, and "" if it has none.
func symbolName(fd *ast.FuncDecl) (name string, generic bool) {
	name = fd.Name.Name
	if fd.Type.TypeParams != nil {
		name, generic = name+"[]", true
	}
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return name, generic
	}
	t, pointer := ast.Unparen(fd.Recv.List[0].Type), false
	if p, ok := t.(*ast.StarExpr); ok {
		t, pointer = ast.Unparen(p.X), true
	}
	args := ""
	switch x := t.(type) {
	case *ast.IndexExpr:
		t, args, generic = x.X, "[]", true
	case *ast.IndexListExpr:
		t, args, generic = x.X, "[]", true
	}
	id, ok := t.(*ast.Ident)
	switch {
	case !ok:
		return "", generic
	case pointer:
		return "(*" + id.Name + args + ")." + name, generic
	}
	return id.Name + args + "." + name, generic
}

// leaks returns where the parameters of a function go.
func (s *sourceFile) leaks(fd *ast.FuncDecl, r leakReports) []Leak {
	unknown := []Leak{{}}
	if fd.Body == nil {
		return unknown
	}
	all := slices.Concat(idents(fd.Recv), idents(fd.Type.Params), idents(fd.Type.Results))
	for _, id := range all {
		// The compiler counts columns up to 255, and goes by //line.
		if p := s.fset.Position(id.Pos()); p.Column >= 255 || p != s.fset.PositionFor(id.Pos(), false) {
			return unknown
		}
	}
	at := func(id *ast.Ident) string { return filepath.ToSlash(s.fset.Position(id.Pos()).String()) }

	results := map[string]string{} // where a variable of that name takes the parameter
	for i, id := range idents(fd.Type.Results) {
		to := strconv.Itoa(i)
		switch {
		case id.Name == "_":
			results["~r"+to] = to
			continue
		case r.moved[at(id)]:
			to = heap
		}
		// Another variable with the name, and on the heap, may be meant.
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if v, ok := n.(*ast.Ident); ok && v.Name == id.Name && r.moved[at(v)] {
				to = ""
			}
			return true
		})
		results[id.Name] = to
	}

	var out []Leak
	params, kinds := s.params(fd)
	for i, id := range params {
		if r.moved[at(id)] {
			out = append(out, Leak{Param: i, Name: id.Name, To: heap})
		}
		for _, l := range r.flows[at(id)] {
			if to, ok := results[l.To]; ok {
				l.To = to
			} else if l.To != call {
				l.To = heap // that, or a variable that is there
			} else if in := s.leadsToFunc(kinds[i]); in < 0 {
				// The compiler takes all that a function in assembly is
				// passed for a function, strings too.
				continue
			} else {
				l.Derefs = max(l.Derefs, in)
			}
			if l.Param, l.Name = i, id.Name; !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
	}
	return out
}

// idents returns the names of parameters or results, with _ for one without.
func idents(l *ast.FieldList) []*ast.Ident {
	var out []*ast.Ident
	if l != nil {
		for _, f := range l.List {
			if out = append(out, f.Names...); len(f.Names) == 0 {
				out = append(out, &ast.Ident{NamePos: f.Pos(), Name: "_"})
			}
		}
	}
	return out
}

// called calls f for the function literals with parameters that may be called
// by the function around them without the compiler losing sight of which one it
// is: on the spot, or by the name of a variable.
func (s *sourceFile) called(f func(lit *ast.FuncLit)) {
	var around []ast.Node
	ast.Inspect(s.file, func(n ast.Node) bool {
		if n == nil {
			around = around[:len(around)-1]
			return true
		}
		if lit, ok := n.(*ast.FuncLit); ok && len(idents(lit.Type.Params)) > 0 {
			var x ast.Node = lit
			for i := len(around) - 1; i >= 0; i-- {
				again := false
				switch p := around[i].(type) {
				case *ast.ParenExpr:
					again = true
				case *ast.CallExpr:
					// With one argument, it may be a conversion.
					again = p.Fun != x && len(p.Args) == 1
					if _, gone := around[i-1].(*ast.GoStmt); p.Fun == x && !gone {
						f(lit) // what go passes on is never on the stack
					}
				case *ast.ValueSpec:
					f(lit)
				case *ast.AssignStmt:
					if j := slices.IndexFunc(p.Rhs, func(e ast.Expr) bool { return e == x }); j >= 0 && j < len(p.Lhs) {
						if _, ok := p.Lhs[j].(*ast.Ident); ok {
							f(lit)
						}
					}
				}
				if !again {
					break
				}
				x = around[i]
			}
		}
		around = append(around, n)
		return true
	})
}

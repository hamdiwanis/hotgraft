package diff

import (
	"go/ast"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Leaks says for each function declared in a package where its parameters go,
// as the compiler tells its callers. The functions are named like symbols,
// without the package: F, (*T).M. Nothing is known about a function that is
// not in it, a generic one for example.
//
// Function literals are in it by position, as in Captures, if the compiler may
// know which one a call calls. It does not say more about those.
type Leaks map[string][]Leak

// Leak is one place a parameter goes.
type Leak struct {
	Param  int    // its number; the receiver, if there is one, is the first
	Name   string // of the parameter
	To     string // heap, call, the number of a result, or "" if that is unknown
	Derefs int    // 0 for the parameter itself, 1 for what it points to, ...
}

const (
	heap = "heap" // kept
	call = "call" // called, and what it returns used
)

// weaker returns a leak that callers compiled against old do not expect.
func weaker(old, now []Leak) *Leak {
	for i, l := range now {
		if l.To == "" || !slices.ContainsFunc(old, func(o Leak) bool {
			return o.Param == l.Param && (o.To == l.To || o.To == heap) && o.Derefs <= l.Derefs
		}) {
			return &now[i]
		}
	}
	return nil
}

var leakReport = regexp.MustCompile(`^(.+?:\d+:\d+): (?:parameter \S+ leaks to (\S+) .*with derefs=(\d+):|(moved to heap): \S+|calls param: \S+ derefs=(\d+))$`)

// leakReports is what the compiler says about parameters.
type leakReports struct {
	flows map[string][]Leak // by the parameter's position; To names a variable
	moved map[string]bool   // positions of the variables that are on the heap
}

func (r *leakReports) add(line string) {
	if !strings.Contains(line, " leaks to ") && !strings.Contains(line, "moved to heap: ") && !strings.Contains(line, "calls param: ") {
		return // most lines
	}
	m := leakReport.FindStringSubmatch(line)
	if m == nil {
		return
	}
	pos := filepath.ToSlash(m[1])
	switch {
	case m[4] != "":
		r.moved[pos] = true
	case m[2] != "":
		n, _ := strconv.Atoi(m[3])
		r.flows[pos] = append(r.flows[pos], Leak{To: m[2], Derefs: n})
	default:
		n, _ := strconv.Atoi(m[5])
		r.flows[pos] = append(r.flows[pos], Leak{To: call, Derefs: n})
	}
}

// add describes the functions in a source file.
func (l Leaks) add(s *sourceFile, reports leakReports) {
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			if name := symbolName(fd); name != "" {
				l[name] = s.leaks(fd, reports)
			}
		}
	}
	s.called(func(lit *ast.FuncLit) {
		p := s.fset.Position(lit.Pos())
		l[filepath.ToSlash(p.Filename)+":"+strconv.Itoa(p.Line)] = nil
	})
}

// symbolName returns the name of a function's symbol without its package, or
// "" for one that is generic.
func symbolName(fd *ast.FuncDecl) string {
	if fd.Type.TypeParams != nil {
		return ""
	}
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return fd.Name.Name
	}
	t, pointer := ast.Unparen(fd.Recv.List[0].Type), false
	if p, ok := t.(*ast.StarExpr); ok {
		t, pointer = ast.Unparen(p.X), true
	}
	id, ok := t.(*ast.Ident)
	switch {
	case !ok:
		return ""
	case pointer:
		return "(*" + id.Name + ")." + fd.Name.Name
	}
	return id.Name + "." + fd.Name.Name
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
	for i, id := range append(idents(fd.Recv), idents(fd.Type.Params)...) {
		if r.moved[at(id)] {
			out = append(out, Leak{i, id.Name, heap, 0})
		}
		for _, l := range r.flows[at(id)] {
			if to, ok := results[l.To]; ok {
				l.To = to
			} else if l.To != call {
				l.To = heap // that, or a variable that is there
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

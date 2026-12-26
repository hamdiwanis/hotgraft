package diff

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// A closure created before a patch (a handler registered at startup) keeps
// running its old code unless that code is redirected to its new version. Two
// things have to be right for that:
//
//   - The new version must be the same closure. The compiler numbers closures
//     by position (F.func1, F.func2), so adding one shifts the ones after it,
//     and redirecting by number would make one handler run another's code.
//   - It must capture the same variables in the same places, since the old
//     closure object holds them. Swapping two captured strings leaves the
//     layout alone and still gives the new code the wrong values.
//
// matchClosures pairs the closures of two compilations with both in mind. A
// closure without a pair keeps its old code.

// Captures describes each function literal (and range-over-func body): its
// signature and the variables it captures, by position ("/dir/file.go:12").
// A closure that is not in it is unknown, and never taken for another one.
type Captures map[string]string

// ReportFlags make the compiler report the variables closures capture, in the
// order of the closure object's fields, and where parameters go. They do not
// change the object, but the compiler then generates code on one core only.
var ReportFlags = []string{"-m=2", "-d=closure=1,escapemutationscalls=1"}

var (
	closureReport = regexp.MustCompile(`^(.+?:\d+(?::\d+)?): (heap|stack) closure, captured vars = \[(.*)\]$`)
	autotmp       = regexp.MustCompile(`\.autotmp_\d+`)
)

// report is what the compiler says about one closure.
type report struct {
	kind string // "heap" or "stack"
	vars []string
}

// Report reads what the compiler prints with ReportFlags. That can be hundreds
// of bytes for each line of the source, so it keeps only what counts.
type Report struct {
	line     []byte // the start of one that is not complete yet
	closures map[string]report
	params   leakReports
}

func (r *Report) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			r.line = append(r.line, p...)
			return n, nil
		}
		if len(r.line) > 0 {
			r.line = append(r.line, p[:i]...)
			r.add(r.line)
			r.line = r.line[:0]
		} else {
			r.add(p[:i])
		}
		p = p[i+1:]
	}
}

func (r *Report) add(line []byte) {
	line = bytes.TrimRight(line, "\r")
	switch {
	case bytes.Contains(line, []byte(" closure, captured vars = ")):
		if m := closureReport.FindStringSubmatch(string(line)); m != nil {
			if r.closures == nil {
				r.closures = map[string]report{}
			}
			// On Windows too the compiler prints paths with slashes.
			r.closures[filepath.ToSlash(m[1])] = report{m[2], strings.Fields(autotmp.ReplaceAllString(m[3], ".autotmp"))}
		}
	case bytes.Contains(line, []byte(" leaks to ")), bytes.Contains(line, []byte("moved to heap: ")), bytes.Contains(line, []byte("calls param: ")),
		bytes.Contains(line, []byte(" escapes to heap in ")) && bytes.Contains(line, []byte("[")):
		r.params.add(string(line))
	}
}

// Parse returns what the report says, once the compiler is done. It names the
// variables; files, the sources by path as passed to the compiler, tell which
// variable each name is.
func (r *Report) Parse(files map[string][]byte) (Captures, Leaks) {
	caps, leaks := Captures{}, Leaks{map[string][]Leak{}, map[string]Generic{}, r.params.instances}
	for path, src := range files {
		fset := token.NewFileSet()
		// The parser's own identifier resolution is enough for local variables,
		// and works without the types of the packages the file imports.
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			continue
		}
		qualify(f)
		s := &sourceFile{fset, f}
		caps.add(path, s, r.closures)
		leaks.add(s, r.params)
	}
	return caps, leaks
}

// add describes the closures in a source file. Literals that start on the
// same line share an entry: if one of them changes, none of them is taken for
// the same.
func (c Captures) add(path string, s *sourceFile, reports map[string]report) {
	var fn ast.Node // the enclosing function declaration, if any
	ast.Inspect(s.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			fn = n
		case *ast.FuncLit, *ast.RangeStmt:
			p := s.fset.Position(n.Pos())
			if p.Filename != path {
				return true // a //line directive: the position names another file
			}
			r, ok := reports[filepath.ToSlash(p.String())]
			if _, loop := n.(*ast.RangeStmt); loop && !ok {
				return true // not over a function
			}
			outer := fn
			if fn == nil || fn.End() < n.End() {
				outer = n
			}
			c[filepath.ToSlash(path)+":"+strconv.Itoa(p.Line)] += s.describe(n, outer, r)
		}
		return true
	})
}

// of returns the description of the closure s; ok is false if it is unknown.
func (c Captures) of(s *obj.ObjSymbol) (desc string, ok bool) {
	desc, ok = c[position(s)]
	return desc, ok
}

// position returns where the function s starts, "" if that is unknown.
func position(s *obj.ObjSymbol) string {
	if s == nil || s.Func == nil || len(s.Func.File) == 0 {
		return ""
	}
	return filepath.ToSlash(strings.TrimPrefix(s.Func.File[0], constants.FileSymPrefix)) + ":" + strconv.Itoa(int(s.Func.StartLine))
}

// lasting reports whether the closure s can outlive the call that made it:
// not if the compiler put it on the stack.
func (c Captures) lasting(s *obj.ObjSymbol) bool {
	d, ok := c.of(s)
	return !ok || !strings.HasPrefix(d, "stack ")
}

// sourceFile is a parsed file, to find the declarations of variables.
type sourceFile struct {
	fset *token.FileSet
	file *ast.File
}

func (s *sourceFile) text(n any) string {
	var sb strings.Builder
	_ = printer.Fprint(&sb, s.fset, n)
	return sb.String()
}

// describe describes a function literal, or a loop over a function, inside
// fn: its signature, and each variable it captures with its declaration. A
// name declared another way may have another type, or be another variable
// altogether.
func (s *sourceFile) describe(lit, fn ast.Node, r report) string {
	var sig string
	switch n := lit.(type) {
	case *ast.FuncLit:
		sig = "func" + s.fields(n.Type.Params) + s.fields(n.Type.Results)
	case *ast.RangeStmt:
		sig = s.declared(n.X, lit, map[*ast.Object]bool{})
	}
	if r.kind == "" {
		// The compiler reports no variables for a literal that captures
		// none, and none for one called on the spot, func() {...}(): what
		// that one uses becomes arguments, in the order it first uses them.
		r.kind = "direct"
		s.captured(lit, func(id *ast.Ident) bool {
			if !slices.Contains(r.vars, id.Name) {
				r.vars = append(r.vars, id.Name)
			}
			return true
		})
	}
	vars := slices.Clone(r.vars)
	for i, name := range vars {
		s.captured(lit, func(id *ast.Ident) bool {
			if id.Name != name {
				return true
			}
			vars[i] += " " + s.declaration(id.Obj, lit, map[*ast.Object]bool{}) + s.uses(id.Obj, fn, r.kind != "heap")
			return false
		})
	}
	return r.kind + " " + sig + "[" + strings.Join(vars, "; ") + "]"
}

// captured calls f for each use in lit of a local variable declared outside
// it, until f returns false.
func (s *sourceFile) captured(lit ast.Node, f func(id *ast.Ident) bool) {
	more := true
	ast.Inspect(lit, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if more && ok && id.Obj != nil && id.Obj.Kind == ast.Var && s.file.Scope.Lookup(id.Name) != id.Obj &&
			(id.Obj.Pos() < lit.Pos() || id.Obj.Pos() >= lit.End()) {
			more = f(id)
		}
		return more
	})
}

// fields returns the types of a parameter or result list, without names.
func (s *sourceFile) fields(l *ast.FieldList) string {
	if l == nil {
		return "()"
	}
	var parts []string
	for _, f := range l.List {
		for range max(1, len(f.Names)) {
			parts = append(parts, s.text(f.Type))
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// declaration returns the source of what gives o its type: a written type,
// or the values it is declared with and, in turn, the local variables those
// use.
func (s *sourceFile) declaration(o *ast.Object, lit ast.Node, seen map[*ast.Object]bool) string {
	if seen[o] {
		return ""
	}
	seen[o] = true
	var values []ast.Expr
	switch d := o.Decl.(type) {
	case *ast.Field:
		return s.text(d.Type)
	case *ast.ValueSpec:
		if d.Type != nil {
			return s.text(d.Type)
		}
		values = d.Values
	case *ast.AssignStmt:
		values = d.Rhs
	case *ast.RangeStmt:
		values = []ast.Expr{d.X}
	}
	var sb strings.Builder
	switch d := o.Decl.(type) {
	case *ast.ValueSpec:
		fmt.Fprint(&sb, slices.IndexFunc(d.Names, func(n *ast.Ident) bool { return n.Obj == o }), "=")
	case *ast.AssignStmt:
		fmt.Fprint(&sb, slices.IndexFunc(d.Lhs, func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Obj == o }), "=")
	}
	for _, v := range values {
		sb.WriteString(s.declared(v, lit, seen) + ",")
		if ta, ok := v.(*ast.TypeAssertExpr); ok && ta.Type == nil {
			// In a type switch the clause gives the type.
			ast.Inspect(s.file, func(n ast.Node) bool {
				if c, ok := n.(*ast.CaseClause); ok && c.Pos() <= lit.Pos() && lit.End() <= c.End() {
					for _, t := range c.List {
						sb.WriteString("case " + s.text(t))
					}
				}
				return true
			})
		}
	}
	return sb.String()
}

// declared returns the source of an expression and the declarations of the
// local variables in it, which together settle its type.
func (s *sourceFile) declared(e ast.Expr, lit ast.Node, seen map[*ast.Object]bool) string {
	if fl, ok := e.(*ast.FuncLit); ok { // its body does not matter
		return "func" + s.fields(fl.Type.Params) + s.fields(fl.Type.Results)
	}
	var sb strings.Builder
	sb.WriteString(s.text(e))
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Var && s.file.Scope.Lookup(id.Name) != id.Obj {
			sb.WriteString(" " + s.declaration(id.Obj, lit, seen))
		}
		return true
	})
	return sb.String()
}

// uses reports what makes the compiler capture o by reference instead of by
// value: assignments after its declaration, and taking its address. A heap
// closure's layout is also compared in the object; others' are not, so for
// those the methods called on o count too, since a method with a pointer
// receiver takes its address.
func (s *sourceFile) uses(o *ast.Object, fn ast.Node, methodsToo bool) string {
	root := func(e ast.Expr) bool {
		for {
			switch t := e.(type) {
			case *ast.ParenExpr:
				e = t.X
			case *ast.SelectorExpr:
				e = t.X
			case *ast.IndexExpr:
				e = t.X
			case *ast.Ident:
				return t.Obj == o
			default:
				return false
			}
		}
	}
	assigned, address := false, false
	var methods []string
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n != o.Decl {
				assigned = assigned || slices.ContainsFunc(n.Lhs, root)
			}
		case *ast.IncDecStmt:
			assigned = assigned || root(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				assigned = assigned || n.Key != nil && root(n.Key) || n.Value != nil && root(n.Value)
			}
		case *ast.UnaryExpr:
			address = address || n.Op == token.AND && root(n.X)
		case *ast.SliceExpr:
			address = address || methodsToo && root(n.X)
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && methodsToo && root(sel.X) {
				methods = append(methods, sel.Sel.Name)
			}
		}
		return true
	})
	out := ""
	if assigned {
		out += " assigned"
	}
	if address {
		out += " address"
	}
	if len(methods) > 0 {
		slices.Sort(methods)
		out += " ." + strings.Join(slices.Compact(methods), ".")
	}
	return out
}

// closureStep matches the innermost closure step of a name, to find a
// closure's immediate parent (F.func1.2 -> F.func1).
var closureStep = regexp.MustCompile(`(?:\.(func|gowrap|deferwrap|)|-(range))(\d+)$`)

// closureTree is how the functions of one object nest.
type closureTree struct {
	parent   map[string]string   // a closure's immediate parent
	children map[string][]string // a function's closures, in source order
}

// closures finds the compiler-generated functions among names. A name that
// only looks like one (a method called func1) has no parent function.
func closures(names map[string][32]byte, prefix string) closureTree {
	t := closureTree{map[string]string{}, map[string][]string{}}
	for name := range names {
		m := closureStep.FindStringSubmatch(name)
		if m == nil || isInit(name, prefix) {
			continue
		}
		p := name[:len(name)-len(m[0])]
		// Closures of package-level variables are named after the package's
		// init function, which exists only if something needs it.
		if _, ok := names[p]; !ok && p != prefix+".init" {
			continue
		}
		t.parent[name] = p
		t.children[p] = append(t.children[p], name)
	}
	for _, c := range t.children {
		slices.SortFunc(c, func(a, b string) int {
			ma, mb := closureStep.FindStringSubmatch(a), closureStep.FindStringSubmatch(b)
			if k := strings.Compare(ma[1]+ma[2], mb[1]+mb[2]); k != 0 {
				return k
			}
			na, _ := strconv.Atoi(ma[3])
			nb, _ := strconv.Atoi(mb[3])
			return na - nb
		})
	}
	return t
}

// root returns the declared function name belongs to.
func (t closureTree) root(name string) string {
	for {
		p, ok := t.parent[name]
		if !ok {
			return name
		}
		name = p
	}
}

// ofKind returns parent's closures of one kind: "func" for literals, "range"
// for the bodies of range-over-func loops.
func (t closureTree) ofKind(parent, kind string) []string {
	var out []string
	for _, c := range t.children[parent] {
		m := closureStep.FindStringSubmatch(c)
		if k := m[1] + m[2]; k == kind || kind == "func" && k == "" {
			out = append(out, c)
		}
	}
	return out
}

// side is one of the two compilations being compared.
type side struct {
	syms map[string]*obj.ObjSymbol
	fp   map[string][32]byte
	caps func() Captures
	tree closureTree
}

func (s *side) captures() Captures {
	if s.caps == nil {
		return nil
	}
	return s.caps()
}

// args describes where the function name takes its arguments and leaves its
// results, as far as their number and sizes tell; "" if it does not exist.
func (s *side) args(name string) string {
	f := s.syms[name]
	if f == nil || f.Func == nil {
		return ""
	}
	info := ""
	if d := s.syms[name+".arginfo1"]; d != nil { // what tracebacks print them by
		info = string(d.Data)
	}
	return fmt.Sprintf("%d %x", f.Func.Args, info)
}

// same reports whether nothing about the old function a and its closures
// differs from the new function b and its closures, so that there is no need to
// know what they capture.
func same(o, n *side, a, b string) bool {
	as, bs := o.tree.children[a], n.tree.children[b]
	if o.fp[a] != n.fp[b] || len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i][len(a):] != bs[i][len(b):] || !same(o, n, as[i], bs[i]) {
			return false
		}
	}
	return true
}

// inside returns Result.Inside. moved is Result.Closures: what is around one
// that did not keep its name makes other closures from now on, even if the
// names in its code are the same.
func inside(o, n *side, moved map[string]string, changed map[string]bool) map[string][]string {
	around := func(t closureTree, name string, f func(outer string)) {
		for p, ok := t.parent[name]; ok; p, ok = t.parent[p] {
			f(p)
		}
	}
	other := map[string]bool{}
	for name := range moved {
		around(o.tree, name, func(outer string) { other[outer] = true })
	}
	out := map[string][]string{}
	for name := range changed {
		around(n.tree, name, func(outer string) {
			if fp, ok := o.fp[outer]; ok && fp == n.fp[outer] && changed[outer] && !other[outer] {
				out[outer] = append(out[outer], name)
			}
		})
	}
	return out
}

// code identifies the code of a function without closures; it is "" for one
// with closures.
func (s *side) code(name string) string {
	if len(s.tree.children[name]) > 0 {
		return ""
	}
	fp := s.fp[name]
	return fmt.Sprintf("%x", fp[:])
}

// matchClosures pairs the closures of oldParent with those of newParent, and
// theirs in turn, and calls pair for each closure of the old code: with its
// new version, or with "" if there is none it can safely continue as.
//
// The wrappers the compiler makes for go and defer statements are left out:
// one that exists belongs to a call already under way, which finishes on the
// old code.
func matchClosures(o, n *side, oldParent, newParent string, pair func(oldName, newName string)) {
	var drop func(name string)
	drop = func(name string) {
		pair(name, "")
		for _, c := range o.tree.children[name] {
			drop(c)
		}
	}
	sameLayout := slices.Equal(ctxTypes(o.syms[oldParent]), ctxTypes(n.syms[newParent]))
	match := func(a, b string) {
		ca, ok1 := o.captures().of(o.syms[a])
		cb, ok2 := n.captures().of(n.syms[b])
		if !ok1 || !ok2 || ca != cb || !sameLayout && o.fp[a] != n.fp[b] {
			drop(a)
			return
		}
		pair(a, b)
		matchClosures(o, n, a, b, pair)
	}
	for _, kind := range []string{"func", "range"} {
		as, bs := o.tree.ofKind(oldParent, kind), n.tree.ofKind(newParent, kind)
		// Closures whose code did not change are fixed points; between two
		// of them, the closures pair up in order if there are as many of
		// them before and after. If not, one was added or removed and
		// there is no telling which.
		i, j := 0, 0
		for _, f := range append(unchanged(o, n, as, bs), [2]int{len(as), len(bs)}) {
			if f[0]-i == f[1]-j {
				for ; i < f[0]; i, j = i+1, j+1 {
					match(as[i], bs[j])
				}
			}
			for ; i < f[0]; i++ {
				drop(as[i])
			}
			j = f[1]
			if i < len(as) {
				match(as[i], bs[j])
				i, j = i+1, j+1
			}
		}
	}
}

// unchanged returns the longest common subsequence of as and bs, as pairs of
// indexes, comparing closures by their code and what they capture.
func unchanged(o, n *side, as, bs []string) [][2]int {
	key := func(s *side, name string) string {
		fp := s.fp[name]
		c, _ := s.captures().of(s.syms[name])
		return string(fp[:]) + c
	}
	ka, kb := make([]string, len(as)), make([]string, len(bs))
	for i, a := range as {
		ka[i] = key(o, a)
	}
	for j, b := range bs {
		kb[j] = key(n, b)
	}
	lcs := make([][]int, len(as)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(bs)+1)
	}
	for i := len(as) - 1; i >= 0; i-- {
		for j := len(bs) - 1; j >= 0; j-- {
			if ka[i] == kb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out [][2]int
	for i, j := 0, 0; i < len(as) && j < len(bs); {
		switch {
		case ka[i] == kb[j]:
			out = append(out, [2]int{i, j})
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			i++
		default:
			j++
		}
	}
	return out
}

// closureCtx begins the type of a closure's context (its captured variables),
// which the enclosing function allocates: until Go 1.27, and from Go 1.28.
var closureCtx = [2]string{"type:noalg.struct { F uintptr", "type:struct { F uintptr"}

// ctxTypes lists the closure contexts s allocates on the heap, in order.
func ctxTypes(s *obj.ObjSymbol) []string {
	if s == nil || !symkind.IsText(s.Kind) {
		return nil
	}
	var out []string
	for _, r := range s.Reloc {
		if strings.HasPrefix(r.SymName, closureCtx[0]) || strings.HasPrefix(r.SymName, closureCtx[1]) {
			out = append(out, r.SymName)
		}
	}
	return out
}

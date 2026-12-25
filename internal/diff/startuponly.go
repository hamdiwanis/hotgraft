package diff

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A patched function that only main or an init function calls is live, and
// nothing happens: func routes() http.Handler has a new route, and the router
// that main made with it does not. This file finds these functions, so that hgo
// can say so.
//
// It must not say so of a function that can run again. Whatever refers to a
// function by other means than a direct call counts as a call that can come at
// any time: a function value, a closure, a go or defer statement (the compiler
// makes a function value for each), an itab, generic code, assembly. So does a
// method that an interface or a lookup by name can lead to, and what earlier
// code refers to, which may still run. If all that is left are direct calls that
// lead back to main.main and to init functions, those are the only way in. Then
// it depends on how far main is. The agent says where the main goroutine is, in
// each function on its stack. A call can still come if main is in a loop around
// it, or has not got there yet, such as shutdown() after <-ctx.Done().
//
// Where that is not certain, the function is left out.

// Links are the references to the program's functions in the object of one of
// its packages.
type Links struct {
	calls  map[string][]site   // the direct calls of a function
	values map[string]bool     // the functions referred to in another way
	types  map[string][]string // the types that have a function as a method, with its name after a space
	// interfaces are the names of the methods that interface types have which
	// are not exported, as in Methods. dynamic are the types whose values get
	// into an interface, and parts the types that a type refers to.
	interfaces map[string]bool
	dynamic    map[string]bool
	parts      map[string][]string
}

// site is a direct call in the function from, at an offset in its code.
type site struct {
	from string
	at   int
}

// ReadLinks reads the object of the package pkgPath. prefixes are the symbol
// prefixes of all of the program's own packages.
func ReadLinks(file, pkgPath string, prefixes []string) (*Links, error) {
	syms, err := readSymbolsOnce(file, pkgPath, false) // the one of the save was read already
	if err != nil {
		return nil, err
	}
	l := &Links{calls: map[string][]site{}, values: map[string]bool{}, types: map[string][]string{}, interfaces: map[string]bool{}, dynamic: map[string]bool{}, parts: map[string][]string{}}
	for name, s := range syms {
		if strings.HasSuffix(name, ".wrapinfo") || strings.HasSuffix(name, "..inittask") {
			continue // for tracebacks, and for the runtime to run the init functions
		}
		typ, isType := strings.CutPrefix(name, "type:")
		if isType && s.IsInterface() {
			for m := range methods(s, syms) {
				if !Exported(m) {
					l.interfaces[m] = true
				}
			}
		}
		code := map[string]bool{}
		if isType && hasMethodSet(name) && !s.IsInterface() {
			for m, funcs := range methodCode(s, syms) {
				for _, f := range funcs {
					if !code[f] && ownerOf(f, prefixes) != "" {
						code[f] = true
						l.types[f] = append(l.types[f], typ+" "+m)
					}
				}
			}
		}
		for _, r := range s.Reloc {
			if t, ok := strings.CutPrefix(r.SymName, "type:"); ok {
				switch {
				case strings.HasPrefix(t, "."):
				case r.Type == reloctype.R_USEIFACE:
					l.dynamic[t] = true
				case isType && t != typ:
					l.parts[typ] = append(l.parts[typ], t)
				}
				continue
			}
			f, value := strings.CutSuffix(r.SymName, "·f")
			switch {
			case code[f] && !value, name == f+"·f", ownerOf(f, prefixes) == "":
			case !value && reloctype.IsDirectCall(r.Type):
				l.calls[f] = append(l.calls[f], site{name, r.Offset})
			default:
				l.values[f] = true
			}
		}
	}
	return l, nil
}

// ownerOf returns the prefix of the package that the symbol name is in, or "".
func ownerOf(name string, prefixes []string) string {
	for _, p := range prefixes {
		if len(name) > len(p) && name[len(p)] == '.' && name[:len(p)] == p {
			return p
		}
	}
	return ""
}

// Own is one of the program's own packages, for StartupOnly.
type Own struct {
	Path   string // as in the object: main for the main package
	Object string // of the code now running
	// Links returns ReadLinks of the object.
	Links func() (*Links, error)
	// Source returns the path of a source file, by its name. The object was
	// compiled from it.
	Source func(name string) string
	// Users are the packages that import it, directly or not.
	Users []string
	// Hidden is whether code can use it that nobody has an object of, since it
	// uses cgo.
	Hidden bool
}

// StartupOnly returns those of the functions funcs that only ran when the
// program started, and that nothing in pkgs, all of the program's own packages,
// calls again. past is what earlier code refers to, and frames is where the main
// goroutine is.
func StartupOnly(funcs []string, pkgs []Own, past *Past, frames []proto.Frame) ([]string, error) {
	x := &startupOnly{pkgs: map[string]Own{}, past: past, frames: map[string][]proto.Frame{}, links: map[string]*Links{}, again: map[string]bool{}, flows: map[string]*flow{}}
	for _, p := range pkgs {
		prefix := obj.PathToPrefix(p.Path)
		x.pkgs[prefix], x.prefixes = p, append(x.prefixes, prefix)
	}
	for _, f := range frames {
		x.frames[f.Func] = append(x.frames[f.Func], f)
	}
	if len(x.frames["main.main"]) == 0 {
		return nil, nil // it has not begun, or is over
	}
	var out []string
	for _, f := range funcs {
		if f == "main.main" || isInit(f, ownerOf(f, x.prefixes)) {
			continue
		}
		if only, err := x.only(f); err != nil {
			return nil, err
		} else if only {
			out = append(out, f)
		}
	}
	return out, nil
}

type startupOnly struct {
	pkgs     map[string]Own // by symbol prefix
	prefixes []string
	past     *Past
	frames   map[string][]proto.Frame // by function
	links    map[string]*Links        // of the packages looked at so far, by prefix
	again    map[string]bool          // the functions known to run again
	flows    map[string]*flow
}

// only reports whether f only runs at startup. It goes through the callers, at
// first only those in the packages that it knows already: most functions are
// used as a value in their own package, or by one that is.
func (x *startupOnly) only(f string) (bool, error) {
	if err := x.read(ownerOf(f, x.prefixes)); err != nil {
		return false, err
	}
	for {
		again, started, seen := x.search(f)
		if !again {
			var more []string
			for name := range seen {
				for _, user := range x.pkgs[ownerOf(name, x.prefixes)].Users {
					if p := obj.PathToPrefix(user); x.links[p] == nil {
						more = append(more, p)
					}
				}
			}
			if len(more) > 0 {
				if err := x.read(more...); err != nil {
					return false, err
				}
				continue
			}
		}
		x.again[f] = again
		return started && !again, nil
	}
}

// read reads the links of packages, by prefix.
func (x *startupOnly) read(prefixes ...string) error {
	slices.Sort(prefixes)
	var todo []Own
	for _, p := range slices.Compact(prefixes) {
		if own, ok := x.pkgs[p]; ok && x.links[p] == nil {
			todo = append(todo, own)
		}
	}
	for _, own := range todo {
		l, err := own.Links()
		if err != nil {
			return err
		}
		x.links[obj.PathToPrefix(own.Path)] = l
	}
	return nil
}

// search looks at everything that x.links has about who can call f. again means
// that something can that runs again, and started that main or an init function
// did. seen are the functions that it looked at, all of them if again is false.
func (x *startupOnly) search(f string) (again, started bool, seen map[string]bool) {
	seen = map[string]bool{f: true}
	for todo := []string{f}; len(todo) > 0; {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if x.again[name] || x.free(name) {
			return true, started, seen
		}
		from := func(c site, old bool) bool {
			for _, frame := range x.frames[c.from] {
				if old || frame.Old || x.flow(c.from).mayFollow(c.at, frame.Offset) {
					return true
				}
			}
			prefix := ownerOf(c.from, x.prefixes)
			switch {
			case prefix == "":
				return true // code of another package that was made for this one
			case c.from == "main.main":
				if m := x.links[prefix]; m.values[c.from] || len(m.calls[c.from]) > 0 {
					return true // the program calls main itself, after a panic for example
				}
				started = true
			case isInit(c.from, prefix):
				started = true
			case !seen[c.from]:
				seen[c.from] = true
				todo = append(todo, c.from)
			}
			return false
		}
		for _, l := range x.links {
			for _, c := range l.calls[name] {
				if from(c, false) {
					return true, started, seen
				}
			}
		}
		for caller, funcs := range x.past.Calls {
			if !funcs[name] {
				continue
			}
			// If main is in the function, but not in an old version, that
			// one is over.
			inOld := slices.ContainsFunc(x.frames[caller], func(f proto.Frame) bool { return f.Old })
			if inOld || len(x.frames[caller]) == 0 {
				if from(site{from: caller}, inOld) {
					return true, started, seen
				}
			}
		}
	}
	return false, started, seen
}

// free reports whether something other than a direct call can get to the
// function name.
func (x *startupOnly) free(name string) bool {
	if x.pkgs[ownerOf(name, x.prefixes)].Hidden || strings.HasSuffix(name, ".abi0") || x.past.Values[name] {
		return true
	}
	for _, l := range x.links {
		if l.values[name] {
			return true
		}
		for _, m := range l.types[name] {
			i := strings.LastIndexByte(m, ' ')
			if typ, method := m[:i], m[i+1:]; (Exported(method) || x.inInterface(method)) && x.dynamic(typ) {
				return true
			}
		}
	}
	return false
}

// inInterface reports whether an interface type has the method, which is not
// exported.
func (x *startupOnly) inInterface(method string) bool {
	for _, l := range x.links {
		if l.interfaces[method] {
			return true
		}
	}
	return false
}

// dynamic reports whether a value of the type typ may get into an interface, by
// itself or as a part of another value. From there, code can come by its
// methods.
func (x *startupOnly) dynamic(typ string) bool {
	todo, seen := []string{}, map[string]bool{}
	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			todo = append(todo, t)
		}
	}
	for _, l := range x.links {
		for t := range l.dynamic {
			add(t)
		}
	}
	for len(todo) > 0 {
		t := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if t == typ {
			return true
		}
		for _, l := range x.links {
			for _, p := range l.parts[t] {
				add(p)
			}
		}
	}
	return false
}

// flow returns the order of the calls in the function name.
func (x *startupOnly) flow(name string) *flow {
	f, ok := x.flows[name]
	if !ok {
		prefix := ownerOf(name, x.prefixes)
		f = readFlow(x.pkgs[prefix], name[len(prefix)+1:], name)
		x.flows[name] = f
	}
	return f
}

// flow tells in which order the calls in a function come. Outside of loops,
// that is the order of its statements, and in a statement, that of the code: the
// compiler moves what it takes for unlikely to the end, but only whole
// statements. nil stands for a function that nothing is known of.
type flow struct {
	lines *obj.Lines
	loops []span // from the first line to the last
	// units are the simple statements, and what others begin with, such as
	// if err := f(); err != nil. Any line with code is in one.
	units []span
	jumps bool // it has a goto
}

type span struct{ first, last int }

func (s span) has(a, b int) bool { return s.first <= min(a, b) && max(a, b) <= s.last }

// mayFollow reports whether the call at one offset in the code can come after
// what is at the other, where a goroutine is.
func (f *flow) mayFollow(call, at int) bool {
	if f == nil || f.jumps {
		return true
	}
	c, now := f.lines.At(call), f.lines.At(at)
	if c == 0 || now == 0 {
		return true
	}
	has := func(s span) bool { return s.has(c, now) }
	switch {
	case slices.ContainsFunc(f.loops, has):
		return true
	case slices.ContainsFunc(f.units, has):
		return call >= at
	}
	return c > now
}

// readFlow reads that of a function in the package own, decl as it is declared:
// "f" or "(*T).f". It returns nil if it does not find the function there.
func readFlow(own Own, decl, symbol string) *flow {
	lines, err := obj.ReadLines(own.Object, symbol)
	if err != nil || lines == nil {
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, own.Source(filepath.Base(lines.File)), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	var fn *ast.FuncDecl
	for _, d := range file.Decls {
		if d, ok := d.(*ast.FuncDecl); ok && d.Body != nil && d.Name.Name == decl[strings.LastIndexByte(decl, '.')+1:] && line(d.Name.Pos()) == lines.Start {
			if fn != nil {
				return nil
			}
			fn = d
		}
	}
	if fn == nil {
		return nil // or a closure
	}
	f := &flow{lines: lines}
	unit := func(first, last token.Pos) { f.units = append(f.units, span{line(first), line(last)}) }
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // a function of its own
		case *ast.ForStmt, *ast.RangeStmt:
			f.loops = append(f.loops, span{line(n.Pos()), line(n.End())})
		case *ast.BranchStmt:
			f.jumps = f.jumps || n.Tok == token.GOTO
		case *ast.IfStmt:
			unit(n.Pos(), n.Body.Pos())
		case *ast.SwitchStmt:
			unit(n.Pos(), n.Body.Pos())
		case *ast.CaseClause:
			unit(n.Pos(), n.Colon)
		case *ast.BlockStmt, *ast.LabeledStmt, *ast.SelectStmt, *ast.CommClause, *ast.TypeSwitchStmt:
			// What they begin with is a statement.
		case ast.Stmt:
			unit(n.Pos(), n.End())
		}
		return true
	})
	return f
}

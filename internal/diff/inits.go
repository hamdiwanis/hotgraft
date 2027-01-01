package diff

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// The compiler puts the initial values that have to be computed into one
// function, PKG.init. It ran at startup and can't run again when a patch adds a
// variable. So a package that got one is compiled once more, with a function
// for each of its variables that assigns the initial value (Initializers): the
// agent calls those of the new ones, and of those whose value is another one
// now (again.go). The same functions, in the code before the change, show which
// those are, and that nothing else in PKG.init is different (NewInits).

// initFunc is what the names of these functions start with. The variables
// follow.
const initFunc = "hotgraft__init_"

// Init is an assignment of initial values: var a, b = f() is one, and var a, b
// = 1, 2 are two.
type Init struct {
	Func string   // the name of its function in the package
	Vars []string // the variables, _ for none
}

// Initializers returns the sources of a package, by name, with a function added
// for each initial value. The compiler will find them in the folder dir, and
// //line comments name them there: up to Go 1.26, it takes the name in one as it
// is, and does not look for the folder of the file.
func Initializers(sources map[string][]byte, dir string) (map[string][]byte, []Init, error) {
	dir = filepath.ToSlash(dir)
	out := map[string][]byte{}
	var inits []Init
	blank := 0
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		src := bytes.TrimPrefix(sources[file], []byte("\xef\xbb\xbf"))
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		text := func(n ast.Node) string {
			return string(src[fset.PositionFor(n.Pos(), false).Offset:fset.PositionFor(n.End(), false).Offset])
		}
		var code bytes.Buffer
		types := false
		add := func(names []*ast.Ident, typ, value ast.Expr) {
			in := Init{}
			for _, n := range names {
				in.Vars = append(in.Vars, n.Name)
			}
			in.Func = initFunc + strings.Join(in.Vars, "__")
			assign := strings.Join(in.Vars, ", ") + " = "
			if !slices.ContainsFunc(in.Vars, func(v string) bool { return v != "_" }) {
				blank++
				in.Func = fmt.Sprintf("%s__%d", initFunc, blank)
				if typ != nil {
					assign = "var _ " + text(typ) + " = "
				}
			}
			// Local types are numbered through the package, so a copy would
			// change the names of others.
			ast.Inspect(value, func(n ast.Node) bool {
				_, ok := n.(*ast.TypeSpec)
				types = types || ok
				return true
			})
			at := fset.Position(value.Pos())
			if at.Filename = filepath.ToSlash(at.Filename); at.Filename == file {
				at.Filename = path.Join(dir, path.Base(file))
			} else { // as a //line in the file says
				at.Filename = strings.TrimPrefix(at.Filename, path.Dir(file)+"/")
			}
			fmt.Fprintf(&code, "\nfunc %s() { %s/*line %s*/%s\n}\n", in.Func, assign, at, text(value))
			inits = append(inits, in)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, spec := range g.Specs {
				s := spec.(*ast.ValueSpec)
				switch {
				case len(s.Values) == len(s.Names):
					for i, n := range s.Names {
						add([]*ast.Ident{n}, s.Type, s.Values[i])
					}
				case len(s.Values) == 1:
					add(s.Names, s.Type, s.Values[0])
				}
			}
		}
		if types {
			return nil, nil, fmt.Errorf("%s: an initial value declares a type", file)
		}
		out[file] = slices.Concat(fmt.Appendf(nil, "//line %s:1\n", path.Join(dir, path.Base(file))), src, code.Bytes())
	}
	return out, inits, nil
}

// Compilation is an object of sources that Initializers returned.
type Compilation struct {
	File  string
	Inits []Init
}

// Inits is how the initialization of a package is different after a change.
type Inits struct {
	// Run is what to call, in the order in which a start of the program would.
	Run []proto.Init

	pkgPath       string
	prefix        string
	before, after *initSide
	d             *Result
	order         []string // the variables that a start sets, in that order
	// run has the functions of Run. again are the variables among those they
	// set that the program has, and depends those of them that only depend on
	// another one: their own initial value is the same.
	run     map[string]bool
	again   map[string]bool
	depends map[string]string
	// gone are functions of the code before, for variables that are no longer
	// there. moved is whether others are set in another order.
	gone  []string
	moved bool
}

// NewInits compares the initialization of package pkgPath before and after a
// change, d. It reports an error if a start would do something else that a patch
// can't do. CheckInits and CheckAgain have to look at the result.
func NewInits(before, after Compilation, pkgPath string, d *Result) (*Inits, error) {
	oldSyms, err := readSymbols(before.File, pkgPath)
	if err != nil {
		return nil, err
	}
	newSyms, err := readSymbols(after.File, pkgPath)
	if err != nil {
		return nil, err
	}
	prefix := obj.PathToPrefix(pkgPath)
	o, n := newInitSide(oldSyms, before, prefix), newInitSide(newSyms, after, prefix)
	in := &Inits{pkgPath: pkgPath, prefix: prefix, before: o, after: n, d: d, run: map[string]bool{}, again: map[string]bool{}, depends: map[string]string{}}

	isNew := map[string]bool{}
	for _, name := range slices.Concat(d.NewVars, d.OtherNew) {
		isNew[name] = true
	}
	// Those that are laid out now, and were computed.
	for _, name := range d.NotLaid {
		if n.of[name].Func == "" {
			return nil, fmt.Errorf("%s has no computed value any more", name)
		}
		if !slices.Contains(o.order, name) && !slices.Contains(n.order, name) {
			in.order = append(in.order, name)
		}
	}
	for _, name := range o.order {
		switch {
		case slices.Contains(n.order, name):
		case n.of[name].Func != "":
			in.order = append(in.order, name)
		case newSyms[name] != nil:
			return nil, fmt.Errorf("%s has no computed value any more", name)
		default:
			in.gone = append(in.gone, prefix+"."+o.of[name].Func)
		}
	}
	in.order = append(in.order, n.order...)
	seen := map[string]bool{}
	for _, name := range in.order {
		it := n.of[name]
		if seen[it.Func] {
			continue
		}
		seen[it.Func] = true
		added := 0
		for _, v := range it.Vars {
			if isNew[prefix+"."+v] {
				added++
			} else if v != "_" && added > 0 {
				return nil, fmt.Errorf("%s has a new value together with a new variable", v)
			}
		}
		switch f := prefix + "." + it.Func; {
		case added > 0 && !isNew[name]:
			return nil, fmt.Errorf("%s has a new value together with a new variable", name)
		case added > 0:
			// The others are laid out, and closures in PKG.init use them.
			if slices.ContainsFunc(it.Vars, func(v string) bool { return slices.Contains(d.NewVars, prefix+"."+v) }) {
				in.run[it.Func] = true
			}
		case o.fp[f] != n.fp[f] || o.fp[f] == [32]byte{}:
			in.set(it)
		}
	}
	if was, now := o.blanks(), n.blanks(); !slices.Equal(was, now) {
		return nil, fmt.Errorf("a variable _ has another initial value")
	}
	in.moved = !slices.Equal(common(o.order, n.order), common(n.order, o.order))

	// The closures in the values that stay go where Objects says.
	for _, it := range before.Inits {
		f := prefix + "." + it.Func
		if o.fp[f] == [32]byte{} || o.fp[f] != n.fp[f] {
			continue
		}
		from, to := map[string]string{}, map[string]string{}
		if err := o.closures(f, from); err != nil {
			return nil, err
		}
		if err := n.closures(f, to); err != nil {
			return nil, err
		}
		for c, a := range from {
			b, moved := d.Closures[a]
			if !moved {
				b = a
			}
			if to[c] != b && b != "" {
				return nil, fmt.Errorf("closure %s became %s, not %s", a, to[c], b)
			}
		}
	}
	return in, in.list()
}

// common returns what is in list and in other.
func common(list, other []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(name string) bool { return !slices.Contains(other, name) })
}

// set notes that the initial value it, of variables that the program has, is
// computed again.
func (in *Inits) set(it Init) {
	in.run[it.Func] = true
	for _, v := range it.Vars {
		if v != "_" {
			in.again[in.prefix+"."+v] = true
		}
	}
}

// list sets Run.
func (in *Inits) list() error {
	n, prefix := in.after, in.prefix
	in.Run = nil
	seen := map[string]bool{}
	for _, name := range in.order {
		it := n.of[name]
		if seen[it.Func] || !in.run[it.Func] {
			continue
		}
		seen[it.Func] = true
		p := proto.Init{Func: prefix + "." + it.Func, Closures: map[string]string{}}
		for _, v := range it.Vars {
			if v == "_" {
				continue
			}
			v = prefix + "." + v
			p.Vars = append(p.Vars, v)
			if in.again[v] {
				p.Again = append(p.Again, proto.Again{Name: v, Size: n.syms[v].Size, Type: n.syms[v].Type})
			}
		}
		if err := n.closures(p.Func, p.Closures); err != nil {
			return err
		}
		in.Run = append(in.Run, p)
	}
	if init := n.syms[prefix+".init"]; init != nil && len(in.Run) > 0 {
		for _, r := range init.Reloc { // the first of them tells for all
			if s := n.syms[r.SymName]; s != nil && isGlobal(r.SymName, prefix) && isVariable(s) && !laidOut(s) && n.of[r.SymName].Func == "" && !slices.Contains(in.Run[0].Unset, r.SymName) {
				in.Run[0].Unset = append(in.Run[0].Unset, r.SymName)
			}
		}
	}
	return nil
}

// computed reports whether PKG.init refers to the new variable name or has a
// part in its value: in var conf = &Config{Port: port()}, it stores the port in
// what conf points to.
func computed(syms map[string]*obj.ObjSymbol, prefix, name string) bool {
	return slices.ContainsFunc(append(partsOf(syms, prefix, name), name), func(s string) bool { return initWrites(syms, prefix, s) })
}

// partsOf returns what the compiler laid out for the value of a variable next
// to it: what it points to, the arrays of its slices.
func partsOf(syms map[string]*obj.ObjSymbol, prefix, name string) (parts []string) {
	todo := []string{name}
	for len(todo) > 0 {
		s := syms[todo[0]]
		todo = todo[1:]
		if s == nil {
			continue
		}
		for _, r := range s.Reloc {
			if strings.HasPrefix(r.SymName, prefix+"..stmp_") && !slices.Contains(parts, r.SymName) {
				parts, todo = append(parts, r.SymName), append(todo, r.SymName)
			}
		}
	}
	return parts
}

// initSide is one of the two objects that NewInits compares.
type initSide struct {
	file   string
	prefix string
	syms   map[string]*obj.ObjSymbol
	fp     map[string][32]byte
	inits  []Init
	of     map[string]Init   // by the symbol of a variable
	parts  map[string]string // the variable that something of partsOf belongs to
	// order lists the variables with an initial value that PKG.init refers to,
	// as it does: it sets them or a part of them, or only reads them.
	order []string
}

func newInitSide(syms map[string]*obj.ObjSymbol, c Compilation, prefix string) *initSide {
	inits := c.Inits
	s := &initSide{file: c.File, prefix: prefix, syms: syms, fp: fingerprints(newHasher(syms, prefix), prefix), inits: inits, of: map[string]Init{}, parts: map[string]string{}}
	for _, in := range inits {
		for _, v := range in.Vars {
			if v != "_" {
				s.of[prefix+"."+v] = in
				for _, p := range partsOf(syms, prefix, prefix+"."+v) {
					s.parts[p] = prefix + "." + v
				}
			}
		}
	}
	// The code that sets a variable comes before any that uses it. Large maps
	// have a function each.
	seen := map[string]bool{}
	var visit func(fn string)
	visit = func(fn string) {
		f, ok := syms[fn]
		if !ok || seen[fn] {
			return
		}
		seen[fn] = true
		relocs := slices.Clone(f.Reloc)
		slices.SortStableFunc(relocs, func(a, b obj.Reloc) int { return a.Offset - b.Offset })
		for _, r := range relocs {
			if strings.HasPrefix(r.SymName, prefix+".init") || isInit(r.SymName, prefix) {
				visit(strings.TrimSuffix(r.SymName, "·f"))
			}
			name := cmp.Or(s.parts[r.SymName], r.SymName)
			if _, ok := s.of[name]; ok && !slices.Contains(s.order, name) {
				s.order = append(s.order, name)
			}
		}
	}
	visit(prefix + ".init")
	return s
}

// blanks returns the fingerprints of what sets no variable but has to run.
func (s *initSide) blanks() (out [][32]byte) {
	for _, in := range s.inits {
		f := s.prefix + "." + in.Func
		if !slices.ContainsFunc(in.Vars, func(v string) bool { return v != "_" }) && !empty(s.syms[f]) {
			out = append(out, s.fp[f])
		}
	}
	return out
}

// closures finds the closures of the function fn among those of PKG.init, which
// has the same code: from then on, they have those names. Both are numbered in
// the order of the source.
func (s *initSide) closures(fn string, names map[string]string) error {
	tree := closures(s.fp, s.prefix)
	line := func(name string) string {
		f := s.syms[name].Func
		if f == nil || len(f.File) == 0 {
			return ""
		}
		return fmt.Sprint(f.File[0], ":", f.StartLine)
	}
	top := func(root string) map[string][]string {
		out := map[string][]string{}
		for _, c := range tree.children[root] {
			out[line(c)] = append(out[line(c)], c)
		}
		return out
	}
	theirs := top(s.prefix + ".init")
	for l, mine := range top(fn) {
		if len(theirs[l]) != len(mine) {
			return fmt.Errorf("closures on the same line: %s", l)
		}
		for i, c := range mine {
			t := theirs[l][i]
			for name := range s.fp {
				rest, ok := strings.CutPrefix(name, c)
				if !ok || rest != "" && rest[0] != '.' && rest[0] != '-' {
					continue
				}
				if _, ok := s.fp[t+rest]; !ok {
					return fmt.Errorf("no closure like %s", name)
				}
				names[name] = t + rest
			}
		}
	}
	return nil
}

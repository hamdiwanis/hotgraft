package diff

import (
	"errors"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// A variable that the program has gets another computed value if
//
//   - the code of the old one only built a value (builds.go). What it did
//     besides that would be done twice, or stay although it is gone.
//   - nothing else has the old value, or has changed it (steady.go).
//   - startup did not use it, but for the values of other variables. Those are
//     computed again too.
//
// This goes by the code of the program, the way CheckInits does it, and for the
// old value by that before the change. The functions that it calls must be those
// that the program started with.

// AgainError is why a variable can't get its new value.
type AgainError struct {
	Vars []string
	Why  string // a sentence
	// Of is set if the initial value of Vars is the same, but depends on this
	// variable, whose value is another one.
	Of string
}

func (e *AgainError) Error() string {
	return strings.Join(e.Vars, ", ") + ": " + e.Why
}

// Around is the program around a package with Inits.
type Around struct {
	// Objects and Before are the other packages of the program that the package
	// imports, directly or not, by package path: as they are after the save, and
	// as they were. Importing are those that import it, after the save.
	// Beside is what else those that import it import.
	Objects, Before, Importing, Beside map[string]string
	// Uses is how the source of all packages uses names, Near how the package
	// itself and those that import it do, and Self only the package itself.
	Uses, Near, Self Pointers
	// Behind are the variables that code uses which is no longer in the source.
	Behind map[string]bool
	// Patched are the functions that the program did not start with.
	Patched map[string]bool
	// Errors are the variables that are set directly to what errors.New or
	// fmt.Errorf returns, before the save and after it.
	Errors map[string]bool
	// Once are functions that ran like startup code (NewStartup).
	Once []string
	// Types is the package, and its imports, after the save.
	Types *types.Package
	// Captures returns what the closures of a package capture, for the code
	// before the save.
	Captures func(pkgPath string) Captures
	// Leaks returns where the parameters of its functions go, likewise.
	Leaks func(pkgPath string) Leaks
}

// OnlyNew reports whether a start would do the same for the variables that the
// program has, and do it in the same order.
func (in *Inits) OnlyNew() bool { return len(in.again)+len(in.gone) == 0 && !in.moved }

// Again returns the variables that the program has and that Run sets.
func (in *Inits) Again() []string { return slices.Sorted(maps.Keys(in.again)) }

func (a *Around) own(pkgPath string) func(path string) bool {
	return func(path string) bool {
		_, imported := a.Objects[path]
		return path == pkgPath || imported || a.Types != nil && path == a.Types.Path()
	}
}

// Depend adds to Run the variables whose initial value is computed from another
// one that Run sets again. CheckInits comes after that.
func (in *Inits) Depend(around *Around) error {
	if len(in.again) == 0 {
		return nil
	}
	code, err := readCode(with(around.Objects, in.pkgPath, in.after))
	if err != nil {
		return err
	}
	setter := code.setter(in.after, in.pkgPath, around.Objects)
	// Most of the time there is none, and all of them together tell that.
	var others []string
	for _, it := range in.after.inits {
		if !in.run[it.Func] {
			others = append(others, in.prefix+"."+it.Func)
		}
	}
	all := code.runs(others, setter)
	uses := map[string]*reach{}
	for more := slices.ContainsFunc(in.Again(), func(v string) bool { return all.by[v] != "" }); more; {
		more = false
		for _, it := range in.after.inits {
			if in.run[it.Func] {
				continue
			}
			f := in.prefix + "." + it.Func
			if uses[f] == nil {
				uses[f] = code.runs([]string{f}, setter)
			}
			for _, v := range slices.Sorted(maps.Keys(in.again)) {
				if _, ok := uses[f].by[v]; !ok {
					continue
				}
				of := v
				if d, ok := in.depends[v]; ok {
					of = d
				}
				var vars []string
				for _, w := range it.Vars {
					if w != "_" {
						vars = append(vars, in.prefix+"."+w)
						in.depends[in.prefix+"."+w] = of
					}
				}
				if len(vars) == 0 {
					return &AgainError{[]string{"_"}, "what it does can't be done again", of}
				}
				in.set(it)
				for _, w := range vars {
					if !slices.Contains(in.order, w) {
						in.order = append(in.order, w)
					}
				}
				more = true
				break
			}
		}
	}
	return in.list()
}

// with returns objects with that of a compilation for the package itself.
func with(objects map[string]string, pkgPath string, side *initSide) map[string]string {
	all := maps.Clone(objects)
	if all == nil {
		all = map[string]string{}
	}
	all[pkgPath] = side.file
	return all
}

// setter returns a function for code.runs: it finds the function that computes
// the value of a variable. Code that uses the variable can get to run what is in
// that value.
func (c code) setter(side *initSide, pkgPath string, objects map[string]string) func(name string) string {
	prefix := obj.PathToPrefix(pkgPath)
	var others []string
	for pkg := range objects {
		if p := obj.PathToPrefix(pkg); p != prefix {
			others = append(others, p)
		}
	}
	return func(name string) string {
		sym := c[name]
		if sym == nil || !isVariable(sym) || basic(sym.Type) {
			return ""
		}
		if by, ok := side.of[name]; ok {
			return prefix + "." + by.Func
		}
		for _, p := range others {
			if isGlobal(name, p) && initWrites(c, p, name) {
				return p + ".init"
			}
		}
		return ""
	}
}

// CheckAgain finds out whether the variables that the program has can get the
// values that Run computes. If the error is an *AgainError, they can't.
func (in *Inits) CheckAgain(around *Around) error {
	if in.OnlyNew() {
		return nil
	}
	before, err := readCode(with(around.Before, in.pkgPath, in.before))
	if err != nil {
		return err
	}
	old := &oldValues{around: around, pkgPath: in.pkgPath, side: in.before, code: before, setter: before.setter(in.before, in.pkgPath, around.Before), types: func(name string) *steady { return in.steadiness(around, name) }}
	for pkg := range with(around.Before, in.pkgPath, in.before) {
		old.own = append(old.own, obj.PathToPrefix(pkg))
	}
	for _, f := range in.gone {
		if name, why := old.leaves(f); why != "" {
			return errors.New("the code of a value that is gone used " + name + ", " + why)
		}
	}
	if in.moved {
		// Those that only build a value can be anywhere.
		rest := func(side *initSide, other *initSide) []string {
			return slices.DeleteFunc(common(side.order, other.order), func(name string) bool {
				_, why := old.leaves(in.prefix + "." + in.before.of[name].Func)
				return why == ""
			})
		}
		if was, now := rest(in.before, in.after), rest(in.after, in.before); !slices.Equal(was, now) {
			return errors.New("another order: " + strings.Join(now, ", ") + ", was " + strings.Join(was, ", "))
		}
	}
	if len(in.again) == 0 {
		return nil
	}

	startup, err := in.startup(around)
	if err != nil {
		return err
	}
	for i := range in.Run {
		run := &in.Run[i]
		fail := func(v, why string) error {
			e := &AgainError{Vars: []string{v}, Why: why, Of: in.depends[v]}
			return e
		}
		for j := range run.Again {
			a := &run.Again[j]
			if by, ok := startup.by[a.Name]; ok {
				return &StartupUse{a.Name, by}
			}
			if around.Types == nil {
				return fail(a.Name, "its type is not known")
			}
			v, ok := around.Types.Scope().Lookup(short(a.Name)).(*types.Var)
			if !ok {
				return fail(a.Name, "its type is not known")
			}
			check := in.steadiness(around, v.Name())
			f := in.before.of[a.Name].Func
			var reach *reach
			if f != "" { // or it had no value
				var name, why string
				if reach, name, why = old.look(in.prefix + "." + f); why != "" {
					return fail(a.Name, "computing the old one used "+name+", "+why)
				}
				// What other variables have stays, unless it called a function
				// or a method that is in one.
				if own := old.code.runs([]string{in.prefix + "." + f}, nil); !own.calls.any && !own.calls.funcs && !own.calls.all && len(own.calls.methods) == 0 {
					reach = own
				}
				check.made = func(t types.Type) bool { return old.made(reach, t) }
				check.unseen = sync.OnceValue(func() bool { return old.unseen(reach) })
			}
			if why := check.variable(v.Name(), v.Type()); why != "" {
				if check.at != "" {
					why += " (field " + check.at + ")"
				}
				return fail(a.Name, why)
			}
			if check.errs {
				made := reach
				if made == nil { // the compiler laid it out
					made = old.code.runs([]string{a.Name}, nil)
				}
				if old.makesError(made) {
					return fail(a.Name, "code may compare errors with those in the old one")
				}
				if typ := old.otherError(made); typ != "" {
					return fail(a.Name, "the old one may have an error with state, "+typ)
				}
			}
			if reach != nil {
				if c := old.state(reach); c != "" && check.funcs {
					return fail(a.Name, "the old one has a function that may have state, "+c)
				}
			}
			u := v.Type().Underlying()
			b, isBasic := u.(*types.Basic)
			_, isFunc := u.(*types.Signature)
			switch {
			case isError(v.Type()):
				if !around.Errors[short(a.Name)] {
					// It may be the error of another variable, or of the standard
					// library. Nothing may give that another text.
					return fail(a.Name, "code may compare errors with the old one")
				}
				a.Error = true
				if by := in.usedBy(run.Func, a.Name); by != "" {
					return fail(a.Name, "the initial value of "+short(by)+" has a copy of it")
				}
			case isBasic && b.Info()&types.IsString != 0:
				a.Text = true
			case !isBasic && !isFunc && !slices.Contains(sizeless, typeName(v.Type())):
				a.Shrinks = true
			}
			if (a.Text || a.Shrinks) && around.Behind[a.Name] {
				return fail(a.Name, "code that is no longer in the source may still use the old one")
			}
		}
	}
	return nil
}

// made reports whether what runs may make a value of type t that something can
// point to: it allocates one, or the compiler has laid it out. There is only
// telling for a struct type that the package itself declares: nothing that it
// imports can have one.
func (o *oldValues) made(r *reach, t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() != o.around.Types || n.TypeArgs() != nil {
		return true
	}
	if _, ok := n.Underlying().(*types.Struct); !ok || contained(n) {
		return true // a pointer to it can be one into another value
	}
	for f := range r.outside {
		if pkg, _ := symbolPackage(f); pkg == "reflect" || strings.HasPrefix(pkg, "encoding") {
			return true // has made one from its type, maybe
		}
	}
	name := o.side.prefix + "." + n.Obj().Name()
	// A type can also be one with this in it: an array, or a type that a
	// function declares (·). Generic code only knows what the type is made of.
	has := func(typ string) bool {
		return strings.Contains(typ, name) || strings.Contains(typ, "·") || strings.Contains(typ, "go.shape.struct")
	}
	for f := range r.by {
		sym := o.code[f]
		switch {
		case sym == nil:
		case symkind.IsText(sym.Kind):
			if strings.Contains(f, "go.shape.struct") || slices.ContainsFunc(sym.Reloc, func(rel obj.Reloc) bool {
				return strings.HasPrefix(rel.SymName, "type:") && !strings.HasPrefix(rel.SymName, "type:*") && has(rel.SymName)
			}) {
				return true
			}
		case strings.Contains(f, "..stmp_") && (sym.Type == "" || has(sym.Type)):
			return true
		}
	}
	return false
}

// contained reports whether another type that the package of n declares has an n
// in it.
func contained(n *types.Named) bool {
	var in func(t types.Type) bool
	in = func(t types.Type) bool {
		if types.Identical(t, n) {
			return true
		}
		if _, ok := types.Unalias(t).(*types.Named); ok {
			return false // has its turn
		}
		switch t := t.Underlying().(type) {
		case *types.Array:
			return in(t.Elem())
		case *types.Struct:
			for f := range t.Fields() {
				if in(f.Type()) {
					return true
				}
			}
		}
		return false
	}
	scope := n.Obj().Pkg().Scope()
	return slices.ContainsFunc(scope.Names(), func(name string) bool {
		t, ok := scope.Lookup(name).(*types.TypeName)
		return ok && t.Name() != n.Obj().Name() && in(t.Type().Underlying())
	})
}

// makesError reports whether what runs makes an error, and does not only refer to
// those of other variables.
func (o *oldValues) makesError(r *reach) bool {
	for f := range r.by {
		if sym := o.code[f]; sym != nil && slices.ContainsFunc(sym.Reloc, func(rel obj.Reloc) bool {
			return strings.Contains(rel.SymName, "errors.errorString") || strings.Contains(rel.SymName, "fmt.wrapError")
		}) {
			return true
		}
	}
	return r.outside["errors.New"] || r.outside["fmt.Errorf"] || r.outside["errors.Join"]
}

// sizeless are types of values that do not decide how much code gets of something.
// A regular expression does: how many groups a match has.
var sizeless = []string{"*strings.Replacer", "*text/template.Template", "*html/template.Template", "*time.Location", "time.Time", "net/netip.Addr", "net/netip.AddrPort", "net/netip.Prefix"}

// StartupUse is an AgainError for a variable that startup has used.
type StartupUse struct{ Name, By string }

func (e *StartupUse) Error() string { return e.By + " may have used " + e.Name }

// steadiness returns what looks at the variable name.
func (in *Inits) steadiness(around *Around, name string) *steady {
	near := around.Near
	if !token.IsExported(name) {
		near = around.Self
	}
	return &steady{uses: around.Uses, near: near, own: around.own(in.pkgPath), leaks: around.Leaks, patched: around.Patched}
}

// usedBy returns a variable whose initial value refers to the variable name and
// that Run sets, besides what f does.
func (in *Inits) usedBy(f, name string) string {
	for _, r := range in.Run {
		if s := in.after.syms[r.Func]; r.Func != f && s != nil && slices.ContainsFunc(s.Reloc, func(r obj.Reloc) bool { return r.SymName == name }) {
			return strings.Join(r.Vars, ", ")
		}
	}
	return ""
}

// startup is like NewStartup, without the initial values that Run computes.
func (in *Inits) startup(around *Around) (*Startup, error) {
	all := with(around.Objects, in.pkgPath, in.after)
	maps.Copy(all, around.Beside)
	maps.Copy(all, around.Importing)
	code, err := readCode(all)
	if err != nil {
		return nil, err
	}
	var roots []string
	for name := range code {
		for pkg := range around.Importing {
			if p := obj.PathToPrefix(pkg); p != in.prefix && isInit(name, p) {
				roots = append(roots, name)
			}
		}
		if isInit(name, in.prefix) && name != in.prefix+".init" && !strings.HasPrefix(name, in.prefix+".map.init.") {
			roots = append(roots, name)
		}
	}
	for _, it := range in.after.inits {
		if !in.run[it.Func] {
			roots = append(roots, in.prefix+"."+it.Func)
		}
	}
	slices.Sort(roots)
	return &Startup{code.runs(append(roots, around.Once...), nil).by}, nil
}

// oldValues looks at the code that computed the values that the program has.
type oldValues struct {
	around  *Around
	pkgPath string
	side    *initSide
	code    code
	own     []string // the symbol prefixes of the packages in code
	setter  func(name string) string
	types   func(variable string) *steady
	known   map[string][2]string
}

// leaves returns what a function that computed a value uses, and why that may
// have left something behind. why is empty if it only built the value.
func (o *oldValues) leaves(f string) (name, why string) {
	if k, ok := o.known[f]; ok {
		return k[0], k[1]
	}
	_, name, why = o.look(f)
	if o.known == nil {
		o.known = map[string][2]string{}
	}
	o.known[f] = [2]string{name, why}
	return name, why
}

// memoryOnly are the functions of the runtime that building a value may call.
var memoryOnly = []string{
	"assert*", "typeAssert*", "interfaceSwitch*", "conv*", "concat*", "slice*", "string*", "intstring", "growslice*", "makeslice*", "makemap*", "map*", "mallocgc*",
	"newobject*", "newarray*", "mem*", "moveSlice*", "typedmem*", "typedslice*", "wb*", "gcWriteBarrier*", "duff*", "panic*", "gopanic", "goPanic*", "gorecover", "deferproc*", "deferreturn",
	"deferrange*", "morestack*", "eface*", "iface*", "f32*", "f64*", "c64*", "c128*", "nilinter*", "inter*", "strhash*", "unsafe*", "rand*", "race*", "countrunes", "decoderune", "cmpstring",
}

func (o *oldValues) look(f string) (r *reach, name, why string) {
	const leaves = "which may have left something behind"
	r = o.code.runs([]string{f}, o.setter)
	sets := func(name string) bool {
		return o.side.of[name].Func != "" && o.side.prefix+"."+o.side.of[name].Func == f
	}
	for _, name := range slices.Sorted(maps.Keys(r.by)) {
		sym, ok := o.code[name]
		switch {
		case o.around.Patched[name]:
			return r, name, "which is not as it was when the program started"
		case ok && symkind.IsText(sym.Kind):
			continue
		case ok:
			if sets(name) || !slices.ContainsFunc(o.own, func(p string) bool { return isGlobal(name, p) }) || !isVariable(sym) {
				continue // what the compiler made
			}
			if o.around.Uses.Changes(name, sym.Type) && !o.same(name) || o.around.Uses.Copies(name) && !basic(sym.Type) && !isFunc(sym.Type) && sym.Type != "type:error" && !o.same(name) {
				return r, name, "which the program may change"
			}
			continue
		}
		if strings.HasPrefix(name, "type:") || strings.HasPrefix(name, "go:") {
			continue
		}
		pkg, rest := symbolPackage(name)
		if r.outside[name] {
			if pkg == "runtime" && matches(memoryOnly, rest) || strings.HasPrefix(pkg, "internal/runtime/maps") || pkg == "internal/bytealg" || rest == "" {
				continue
			}
			if ok, _ := builds(name); ok {
				continue
			}
			return r, name, leaves
		}
		// A variable of another package, or the compiler's own. Only its
		// name tells whether code changes it.
		if pkg == "runtime" || pkg == "" {
			continue
		}
		if slices.Contains(o.own, pkg) {
			return r, name, leaves // it has no code in the object
		}
		if n := short(rest); o.around.Uses.has("<"+n) || o.around.Uses.has("&"+n) || o.around.Uses.has("!"+n) && !slices.Contains([]string{"encoding/base64", "encoding/base32", "encoding/binary", "time"}, pkg) {
			return r, name, leaves
		}
	}
	// A function that it called and that belongs to another variable may have
	// counted, or noted what it was given.
	own := o.code.runs([]string{f}, nil)
	others := &reach{by: maps.Clone(r.by), stored: maps.Clone(r.stored)}
	for _, had := range []map[string]string{own.by, own.stored} {
		for name := range had {
			delete(others.by, name)
			delete(others.stored, name)
		}
	}
	if own.calls.any || own.calls.funcs || own.calls.all || len(own.calls.methods) > 0 {
		if c := o.state(others); c != "" {
			return r, c, leaves
		}
	}
	return r, "", ""
}

// same reports whether the types say that code does not change a variable of
// the program.
func (o *oldValues) same(name string) bool {
	return o.types(short(name)).keeps(o.around.Types, name)
}

func (p Pointers) has(key string) bool {
	_, ok := p[key]
	return ok
}

// stateless are types, besides the basic ones, of what a closure can capture
// without having something that changes.
var stateless = []string{"*regexp.Regexp", "crypto/elliptic.Curve", "crypto/mldsa.Parameters", "time.Duration", "error"}

// otherError returns a type of errors that what runs makes, besides those of
// errors.New and fmt.Errorf: its methods can do anything.
func (o *oldValues) otherError(r *reach) string {
	for _, name := range slices.Sorted(maps.Keys(r.by)) {
		if typ, ok := strings.CutPrefix(name, "go:itab."); ok && strings.HasSuffix(typ, ",error") {
			if typ = strings.TrimSuffix(typ, ",error"); !strings.HasPrefix(typ, "*errors.") && !strings.HasPrefix(typ, "*fmt.") {
				return typ
			}
		}
	}
	return ""
}

// unseen reports whether there may be a function in an old value that captured
// nothing. It is not on the heap, and a copy of it is the same as one that
// others have for themselves.
func (o *oldValues) unseen(r *reach) bool {
	captured := false
	for f := range r.values {
		if strings.HasSuffix(f, "-fm") {
			captured = true // what the method is of
			continue
		}
		vars, known := o.captures(f)
		if rootOf(f) == f || !known || vars == "" {
			return true
		}
		captured = true
	}
	return !captured
}

// captures returns the description of what the closure f captures.
func (o *oldValues) captures(f string) (vars string, known bool) {
	i := slices.IndexFunc(o.own, func(p string) bool { return strings.HasPrefix(f, p+".") })
	if sym := o.code[f]; sym != nil && i >= 0 && o.around.Captures != nil {
		pkg := o.pkgPath
		for p := range o.around.Before {
			if obj.PathToPrefix(p) == o.own[i] {
				pkg = p
			}
		}
		if desc, ok := o.around.Captures(pkg).of(sym); ok {
			_, vars, _ := strings.Cut(desc, "[")
			return strings.TrimSuffix(vars, "]"), true
		}
	}
	return "", false
}

// bound reports whether the method value f, whose name ends in -fm, may have
// state: what it was made of, if code can change that.
func (o *oldValues) bound(f string) bool {
	pkg, rest := symbolPackage(f)
	t, star := rest[:max(0, strings.LastIndexByte(rest, '.'))], ""
	if in, ok := strings.CutPrefix(t, "(*"); ok {
		t, star = strings.TrimSuffix(in, ")"), "*"
	}
	if path := star + pkg + "." + t; slices.Contains(stateless, path) {
		return false
	} else if k, ok := immutable[path]; ok {
		return len(k.changes) > 0
	}
	p := findPackage(o.around.Types, pkg)
	if p == nil {
		return true
	}
	n, ok := p.Scope().Lookup(t).(*types.TypeName)
	if !ok {
		return true
	}
	s := o.types("")
	s.near, s.reads = nil, true
	if t, ok := n.Type().(*types.Named); !ok || !s.ours(t) {
		return true
	}
	// Without a name, every method that is declared counts as called.
	return s.part(place{shared: star != ""}, n.Type()) != "" || s.funcs
}

// state returns a closure among those that are in an old value, which may have
// changed what it has captured.
func (o *oldValues) state(r *reach) string {
	all := maps.Clone(r.stored)
	maps.Copy(all, r.by)
	for _, f := range slices.Sorted(maps.Keys(all)) {
		sym, root := o.code[f], rootOf(f)
		if strings.HasSuffix(f, "-fm") && o.bound(f) {
			return f
		}
		if sym == nil || !symkind.IsText(sym.Kind) || root == f {
			continue // not a closure
		}
		if m := closureStep.FindStringIndex(f); strings.Contains(root, "."+initFunc) && f[:m[0]] == root {
			continue // there is nothing that it could capture
		}
		vars, ok := o.captures(f)
		if !ok {
			return f
		}
		if vars == "" {
			continue
		}
		for _, v := range strings.Split(vars, "; ") {
			if _, typ, _ := strings.Cut(v, " "); !basic(typ) && !slices.Contains(stateless, strings.ReplaceAll(typ, `"`, "")) {
				return f
			}
		}
	}
	return ""
}

package diff

import (
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// The initial value of a new variable is computed while the program runs, not
// before, and before the rest of the patch is live. CheckInits finds out
// whether that could make a difference that a start would not have.

// InitUse is something that the function of in uses and should not.
type InitUse struct {
	Vars []string // those that it sets
	Name string   // what it uses
	Why  string   // the rest of the sentence: which ...
}

func (e *InitUse) Error() string {
	return strings.Join(e.Vars, ", ") + " uses " + e.Name + ", " + e.Why
}

// flagPackages register command line flags, which are parsed at startup, and
// are not made for doing that while other code looks at them.
var flagPackages = []string{"flag", "github.com/spf13/pflag"}

// readFlags are functions of other packages that use flags: a test program
// panics if one is called before main.
var readFlags = []string{"testing.Short", "testing.Verbose", "testing.CoverMode"}

// readEnv are the functions that read environment variables, and setEnv those
// that change them, by name only: a testing.T has one too.
var (
	readEnv = []string{"os.Getenv", "os.LookupEnv", "os.Environ", "os.ExpandEnv", "syscall.Getenv", "syscall.Environ"}
	setEnv  = []string{"Setenv", "Unsetenv", "Clearenv"}
)

// readDir and setDir are the same for the working directory, and readLocal for
// time.Local, which these functions use, or are about.
var (
	readDir   = []string{"path/filepath.Abs", "os.Getwd", "syscall.Getwd"}
	setDir    = []string{"Chdir", "Fchdir"}
	readLocal = []string{"time.Local", "time.Now", "time.Unix", "time.UnixMilli", "time.UnixMicro", "time.Parse", "time.ParseInLocation", "time.LoadLocation", "time.Time.Local",
		"time.(*Time).UnmarshalText", "time.(*Time).UnmarshalJSON", "time.(*Time).UnmarshalBinary", "time.(*Time).GobDecode"}
)

// CheckInits looks at all that inits, functions of the package pkgPath in the
// object that after describes, may call. objects are the other packages of the
// program that it imports, directly or not, as they are after the save, by
// package path; without are those among them that have none (they use cgo).
// saved is what the save changes, by package path, with nil for a package that
// is new to the program. uses is how the source of all packages of the program
// uses names. If the error is an *InitUse, the program has to restart.
//
// Neither may they call code that does so indirectly and still goes to the old
// version of a function, or finds the old value of a variable. Nor may they use
// a variable that something changes: its value now is not the one at startup,
// and code that only ever ran at startup needs no lock for it. If the source
// does not tell, the variable goes to Init.Reads. Packages from elsewhere are
// not looked at: what they export can be called at any time. That they may find
// another environment than at startup only counts if the program sets it.
//
// pkg is the package with its types, which can tell that a method does not
// change a variable. It can be nil. again are variables of other packages that get
// a computed value too.
func CheckInits(objects map[string]string, without []string, pkgPath string, after Compilation, inits []proto.Init, saved map[string]*Result, uses Pointers, pkg *types.Package, again ...string) error {
	all := map[string]string{pkgPath: after.File}
	maps.Copy(all, objects)
	code, err := readCode(all)
	if err != nil {
		return err
	}
	prefix := obj.PathToPrefix(pkgPath)
	w := &initWalk{code: code, uses: uses, pkg: pkg, again: map[string]bool{}, inits: map[string]bool{},
		setter:  code.setter(&initSide{of: after.sets(prefix)}, pkgPath, objects),
		changed: map[string]bool{}, fresh: map[string]bool{}, values: map[string]bool{}, moved: map[string]bool{},
		reads: map[string]bool{}, sets: map[string]string{}, later: map[string]bool{}, old: map[string]bool{}}
	for pkg, d := range saved {
		p := obj.PathToPrefix(pkg)
		if d == nil {
			w.added = append(w.added, p)
			continue
		}
		for _, name := range slices.Concat(d.Changed, d.Wrappers) {
			w.changed[name] = true
		}
		for _, name := range slices.Concat(d.Added, d.NewVars, d.OtherNew) {
			w.fresh[name] = true
		}
		for _, v := range d.Values {
			w.values[v.Name] = true
		}
		w.moved[p] = len(d.Closures) > 0
	}
	for _, name := range again {
		w.values[name] = true
	}
	for pkg := range all {
		w.own = append(w.own, obj.PathToPrefix(pkg))
	}
	for _, pkg := range without {
		w.without = append(w.without, obj.PathToPrefix(pkg))
	}
	for v, in := range after.sets(prefix) {
		w.sets[v] = prefix + "." + in.Func
	}
	w.steady = &steady{uses: uses, own: func(path string) bool { return all[path] != "" }}
	for name := range w.changed {
		w.closures = w.closures || strings.HasPrefix(name, prefix+".init.")
	}
	for _, in := range inits {
		w.fresh[in.Func], w.inits[in.Func] = true, true
		for _, v := range in.Vars {
			w.later[v] = true
		}
		for _, a := range in.Again {
			w.again[a.Name] = true
		}
	}
	for i, in := range inits {
		for _, v := range in.Vars {
			delete(w.later, v)
		}
		w.used = &inits[i]
		if name, why := w.from(in.Func); why != "" {
			return &InitUse{in.Vars, name, why}
		}
	}
	// The first of them checks for all.
	for _, name := range slices.Sorted(maps.Keys(w.reads)) {
		v, ok := w.value(name)
		if !ok {
			return &InitUse{inits[0].Vars, name, "which the program may change"}
		}
		inits[0].Reads = append(inits[0].Reads, v)
	}
	return nil
}

// sets returns the initial values by the symbols of the variables that they set.
func (c Compilation) sets(prefix string) map[string]Init {
	out := map[string]Init{}
	for _, in := range c.Inits {
		for _, v := range in.Vars {
			if v != "_" {
				out[prefix+"."+v] = in
			}
		}
	}
	return out
}

// initWalk is what CheckInits knows, by the names of symbols.
type initWalk struct {
	code code
	// What the names of a package's symbols start with: the packages in code,
	// those that are new to the program, and those without an object.
	own, added, without []string
	uses                Pointers
	// Functions that changed, functions and variables that are new, variables
	// with another initial value.
	changed, fresh, values map[string]bool
	moved                  map[string]bool   // the packages, as in own, whose closures got other names
	sets                   map[string]string // the function that sets a variable of the package itself
	later                  map[string]bool   // variables that are not set yet
	closures               bool              // closures in initial values changed
	reads                  map[string]bool   // variables that may have changed
	// again are variables that get another value, and inits the functions for
	// initial values, which are the only code that already finds it.
	again, inits map[string]bool
	setter       func(name string) string
	pkg          *types.Package
	steady       *steady
	old          map[string]bool // what holdsOld said
	used         *proto.Init     // what from notes what it finds in: Uses, Dir, Env and Local
}

// from follows what the function fn uses, and stops at the first thing that it
// should not.
func (w *initWalk) from(fn string) (name, why string) {
	// A symbol that comes with the patch refers to others that do, and to the
	// program's. The program's own only lead to the program's.
	type use struct {
		name string
		old  bool
	}
	// Function values that are only stored find everything as it should be by
	// the time that someone calls them.
	runs := w.code.runs([]string{fn}, w.setter)
	seen := map[use]bool{}
	todo := []use{{fn, false}}
	for len(todo) > 0 {
		u := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[u] {
			continue
		}
		seen[u] = true
		refs, methods := w.code.refs(u.name)
		for i, name := range append(refs, methods...) {
			f, value := strings.CutSuffix(name, "·f")
			root := rootOf(f)
			sym, old := w.code[name], !w.isFresh(root)
			if _, stored := runs.stored[f]; stored {
				continue
			}
			w.used.Env = w.used.Env || slices.Contains(readEnv, f)
			w.used.Dir = w.used.Dir || slices.Contains(readDir, f)
			w.used.Local = w.used.Local || slices.Contains(readLocal, f)
			switch {
			case slices.ContainsFunc(w.without, func(p string) bool { return strings.HasPrefix(name, p+".") }):
				return f, "which is in a package that uses cgo"
			case slices.ContainsFunc(flagPackages, func(p string) bool { return strings.HasPrefix(name, obj.PathToPrefix(p)+".") }):
				return f, "but flags are parsed at startup"
			case slices.Contains(readFlags, f):
				return f, "but flags are parsed at startup"
			case slices.Contains(readEnv, f) && slices.ContainsFunc(setEnv, w.uses.Names):
				return f, "but the program sets environment variables"
			case slices.Contains(readDir, f) && slices.ContainsFunc(setDir, w.uses.Names):
				return f, "but the program changes its working directory"
			case slices.Contains(readLocal, f) && (w.uses.has("<Local") || w.uses.has("&Local")):
				return f, "but the program sets time.Local"
			case w.again[name] && w.inits[u.name]:
				continue // they share a copy
			case w.values[name] || w.again[name]:
				return f, "whose initial value changed in the same save"
			case w.later[name]:
				return f, "which gets its initial value later"
			case w.changed[f] || w.changed[root]:
				// New code uses the program's function values and types too.
				if u.old || value || i >= len(refs) {
					return f, "which changed in the same save"
				}
				old = false
			case slices.ContainsFunc(w.own, func(p string) bool { return strings.HasPrefix(name, p+"..") }):
				old = u.old // the compiler's own
			case !w.isFresh(name) && w.variable(name) != "":
				typ := w.variable(name)
				w.use(name, typeNameOf(w.pkg, name, sym.Type), sym.Size)
				keeps := w.steady.keeps(w.pkg, name)
				if w.uses.Changes(name, typ) && !keeps || isFunc(typ) && len(sym.Reloc) == 0 {
					return f, "which the program may change"
				}
				if w.uses.Copies(name) && !keeps && !basic(typ) && !isFunc(typ) && typ != "type:error" && typ != "type:embed.FS" {
					w.reads[name] = true
				}
				if by, ok := w.sets[name]; ok && !basic(typ) {
					// It may hold functions, or values with methods.
					if w.closures && slices.ContainsFunc(w.code.uses(by), func(c string) bool { return strings.HasPrefix(c, by+".") }) {
						return f, "which has functions that may have changed in the same save"
					}
					todo = append(todo, use{by, true})
				} else if !ok && !basic(typ) && w.holdsOld(name) {
					return f, "which has functions that may have changed in the same save"
				}
			}
			todo = append(todo, use{name, old})
		}
	}
	return "", ""
}

// use notes that the function uses a variable of the program.
func (w *initWalk) use(name, typ string, size int64) {
	if !slices.ContainsFunc(w.used.Uses, func(a proto.Again) bool { return a.Name == name }) {
		w.used.Uses = append(w.used.Uses, proto.Again{Name: name, Type: typ, Size: size})
	}
}

// isFresh reports whether a function or variable comes with the patch, and the
// program had none of that name.
func (w *initWalk) isFresh(name string) bool {
	return w.fresh[name] || slices.ContainsFunc(w.added, func(p string) bool { return strings.HasPrefix(name, p+".") })
}

// holdsOld reports whether a variable of another package may hold functions
// that the save changes: whether the init of the package, if it computes the
// variable, leads to one. Until the patch is live, those are the old ones.
func (w *initWalk) holdsOld(name string) bool {
	i := slices.IndexFunc(w.own, func(p string) bool { return isGlobal(name, p) })
	if i < 0 || !initWrites(w.code, w.own[i], name) {
		return false
	}
	pkg := w.own[i]
	if old, ok := w.old[pkg]; ok {
		return old
	}
	seen := map[string]bool{}
	todo := []string{pkg + ".init"}
	for len(todo) > 0 && !w.old[pkg] {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if f := strings.TrimSuffix(name, "·f"); w.changed[f] || w.changed[rootOf(f)] {
			w.old[pkg] = true
		}
		if !seen[name] {
			seen[name] = true
			todo = append(todo, w.code.uses(name)...)
		}
	}
	return w.old[pkg]
}

// variable returns the type of name, if that is a variable of one of the
// program's packages, else "".
func (w *initWalk) variable(name string) string {
	sym, ok := w.code[name]
	switch {
	case !ok || !slices.ContainsFunc(w.own, func(p string) bool { return isGlobal(name, p) }):
	case isVariable(sym):
		if pkg, _, ok := obj.UnnamedType(sym.Type); ok && pkg == "type:embed." {
			return "type:embed.FS" // the only one that a variable can have
		}
		return sym.Type
	case sym.Kind == symkind.SDATA || sym.Kind == symkind.SNOPTRDATA:
		// The compiler leaves out the type of an embedded file.
		return map[int]string{8: "type:embed.FS", 16: "type:string", 24: "type:[]uint8"}[len(sym.Data)]
	}
	return ""
}

// rootOf returns the function that a closure is in, or the name itself.
func rootOf(name string) string {
	for {
		m := closureStep.FindStringIndex(name)
		if m == nil || m[0] == 0 {
			return name
		}
		name = name[:m[0]]
	}
}

// value returns the initial value of a variable, as Value.Old, for the agent to
// compare with. ok is false if there is no telling what it is.
func (w *initWalk) value(name string) (v proto.Value, ok bool) {
	for _, p := range w.own {
		if !isGlobal(name, p) {
			continue
		}
		sym := w.code[name]
		if !laidOut(sym) && initWrites(w.code, p, name) {
			return v, false
		}
		im, err := newHasher(w.code, p).image(sym)
		if err != nil {
			return v, false
		}
		for _, b := range im.blocks {
			for _, r := range b.Refs {
				if w.moved[p] && strings.HasPrefix(r.Func, p+".init.") {
					return v, false
				}
			}
		}
		return proto.Value{Name: name, Old: im.blocks}, true
	}
	return v, false
}

// laidOut reports whether a variable has a value other than zero in the object.
func laidOut(s *obj.ObjSymbol) bool {
	return len(s.Reloc) > 0 || slices.ContainsFunc(s.Data, func(b byte) bool { return b != 0 })
}

// Changes reports whether code changes the variable of this name and type, or
// what it points to, or may do so with a pointer to it. A method of an embed.FS
// and a part of a string don't lead to that.
func (p Pointers) Changes(name, typ string) bool {
	short := name[strings.LastIndexByte(name, '.')+1:]
	itself, pointer := p[short]
	_, method := p["!"+short]
	_, assigned := p["="+short]
	if basic(typ) || typ == "type:embed.FS" {
		return itself || assigned
	}
	return pointer || method || assigned
}

// Names reports whether code calls something of this name, or passes it on.
func (p Pointers) Names(name string) bool {
	_, call := p["!"+name]
	_, value := p["~"+name]
	return call || value
}

// Copies reports whether code copies the variable of this name to where it
// could change what that points to.
func (p Pointers) Copies(name string) bool {
	_, ok := p["~"+name[strings.LastIndexByte(name, '.')+1:]]
	return ok
}

// basic reports whether typ, the name of its descriptor, is a type without
// parts, pointers or methods.
func basic(typ string) bool {
	switch strings.TrimPrefix(typ, "type:") {
	case "bool", "string", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64", "complex64", "complex128":
		return true
	}
	return false
}

func isFunc(typ string) bool { return strings.HasPrefix(typ, "type:func(") }

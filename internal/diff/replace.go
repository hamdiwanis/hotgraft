package diff

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// A function whose signature changed can't be redirected to its new version:
// whoever still calls the old one passes its arguments, and expects its
// results, where the old one has them. So the new version becomes a function
// of its own, with a name that the old one loses, and the old one stays behind
// for the calls under way. That is as good as a fresh build if nothing enters
// the old one any more once the patch is in. This file finds out whether that
// can be proven. If not, the program restarts.
//
// Let R be the functions left behind ("replaced"): those whose signature
// changed; the wrappers the compiler made around them (for a method promoted by
// embedding, for a method value), whose arguments moved with theirs; and the
// functions that the save removes and that call one of R. The patch is right
// if
//
//  1. whatever refers to a function of R, in all code and data the program ever
//     had, is a direct call or jump, and the function it is in is itself in R
//     or one whose every copy the patch redirects to new code; and
//  2. once the redirects are written, there is a moment at which no goroutine
//     has a frame of a function with such a call, in a copy from before the
//     patch.
//
// Proof. Suppose that something enters a function f of R after that moment,
// and take the first time this happens. There are two ways into a function: an
// instruction that names it, or its address in memory. The address gets into
// memory only from code or data that refers to f by other means than a call,
// and 1 rules that out. So a call instruction in a copy c from before the
// patch did it, in a frame of c. That frame is younger than the moment, by 2.
// So c was entered after it. c is not in R, as this is the first time. Then all
// copies of c are redirected, and who enters one is in the new code, which
// calls the new f. Contradiction.
//
// A call of f that is under way at that moment finishes in the old code, as it
// does when only the body of a function changes.
//
// What "refers to" covers: the compiler writes a relocation for every
// reference to a function, in code, in the object of a function value (F·f), an
// itab, a dictionary of generics, a variable's initial value, a table of
// deferred or init functions. So the objects of the program's packages have
// them all, those of its dependencies included: these can't import the
// program, but go:linkname can name anything, so they are looked through too
// (Dynamic.Refers). Assembly can only call a function through a wrapper that
// the compiler makes for it (F.abi0).
//
// Three kinds of code need a closer look.
//
//   - Closures. One that exists can be stored anywhere, so its address in the
//     code around it says nothing. If the new code has a closure that can take
//     over from it (matchClosures), it is redirected like a function. If not, and
//     it can outlive the call that made it, it may run at any time: nothing is
//     proven if it calls a function of R. If it can't outlive that call, it is
//     part of the function around it: that one has to be redirected and left.
//     The functions that the compiler makes for go and defer statements are
//     such parts too. Only the statement refers to them. A goroutine that has
//     not started yet has a frame of its function. What is deferred has none
//     before it runs, but it can't outlive the function that defers it: that
//     one has to be left, and for a defer in the body of a loop over a
//     function, it is the function around the loop.
//   - Methods. The type descriptor refers to all methods of a type, and the
//     process keeps the one it has. It is read to convert a value to an
//     interface type that has the method, and by reflection, to look a method
//     up. Whether that can happen is known from the interface types in the
//     program and its uses of reflection: Replaced.Methods is what has to be
//     checked, by the caller, and again whenever a save brings new code.
//   - Code that is no longer in the source. It can still run: in a loop that
//     never ends, in a closure that kept its old code, in a function that was
//     removed while a goroutine was on its way to it, or as a function value
//     made by a line that is gone. Past remembers what it refers to.
//
// Package initialization that calls a function of R would do something else in
// a fresh build, so that is a restart, as for any change to it. So is a call
// in main.main, without waiting: it is running, and never left.
//
// Point 2 is for the agent (Request.Leave), after it wrote the redirects.

// Package is one of the program's own packages, before and after a save.
type Package struct {
	Path     string
	Old, New string // objects; New is "" if the save does not compile it
	// The results of Signatures. OldSigs also has functions that are gone.
	OldSigs, NewSigs map[string]string
	Gone             Gone
}

// Replaced says which functions a save replaces by functions with another
// signature.
type Replaced struct {
	// Funcs is R, by symbol, with the changed function that each is there for.
	// What the names stand for in the new code has nothing to do with the
	// functions that have them now.
	Funcs map[string]string
	// Methods are the types that have such a function for a method.
	Methods map[string]ReplacedMethods
	// Leave are functions that called one of R in an earlier version, with
	// what that is there for. They are named as in the code before the save.
	Leave map[string]string
	// Refused are the changed functions that can't be replaced.
	Refused []Refusal
}

// has reports whether f is one of r.Funcs.
func (r *Replaced) has(f string) bool {
	if r == nil {
		return false
	}
	_, ok := r.Funcs[f]
	return ok
}

// method reports whether the method name of the type typ is one of r.Methods.
func (r *Replaced) method(typ, name string) bool { return r != nil && r.Methods[typ].Names[name] }

// ReplacedMethods are methods of a type, by the keys of Methods.
type ReplacedMethods struct {
	Names map[string]bool
	Sets  MethodSets
}

// Refusal says why a function can't be replaced while the program runs. Each %s
// in Why stands for a symbol of By.
type Refusal struct {
	Func, Why string
	By        []string
}

// ref is a reference to a function.
type ref struct {
	from string
	call bool
}

// object is a compiled package, by what refers to its functions and others.
type object struct {
	syms   map[string]*obj.ObjSymbol
	prefix string
	tree   closureTree
	refs   map[string][]ref // by what they refer to
}

func readObject(file, pkgPath string) (*object, error) {
	syms, err := readSymbols(file, pkgPath)
	if err != nil {
		return nil, err
	}
	o := &object{syms: syms, prefix: obj.PathToPrefix(pkgPath), refs: map[string][]ref{}}
	names := map[string][32]byte{}
	for name, s := range syms {
		if symkind.IsText(s.Kind) {
			names[name] = [32]byte{}
		}
		if strings.HasSuffix(name, ".wrapinfo") {
			continue // for tracebacks: the function that a wrapper is for
		}
		for _, r := range s.Reloc {
			if mayBeFunc(r.SymName) {
				o.refs[r.SymName] = append(o.refs[r.SymName], ref{name, reloctype.IsDirectCall(r.Type)})
			}
		}
	}
	o.tree = closures(names, o.prefix)
	return o, nil
}

// mayBeFunc leaves out most of what is not a function of a package.
func mayBeFunc(name string) bool {
	return name != "" && !strings.HasPrefix(name, "type:") && !strings.HasPrefix(name, "runtime.") && !strings.HasPrefix(name, "go:string.")
}

// statement matches the function the compiler makes for a go or defer
// statement.
var statement = regexp.MustCompile(`\.(gowrap|deferwrap)\d+$`)

// loopBody matches what the compiler makes for the body of a loop over a
// function.
var loopBody = regexp.MustCompile(`-range\d+$`)

// replacer finds out what a save replaces.
type replacer struct {
	*Replaced
	pkgs     []Package
	old, new map[string]*object // of the packages the save compiles
	rest     map[string]*object // of the others, as far as they were looked at
	past     *Past
}

// Replace finds out which functions the save of pkgs, all of the program's own
// packages, replaces, and which of the changed ones can't be. past is what the
// program ran before.
func Replace(pkgs []Package, past *Past) (*Replaced, error) {
	x := &replacer{
		Replaced: &Replaced{Funcs: map[string]string{}, Methods: map[string]ReplacedMethods{}, Leave: map[string]string{}},
		pkgs:     pkgs, past: past,
		old: map[string]*object{}, new: map[string]*object{}, rest: map[string]*object{},
	}
	changes := map[string][]string{}
	for _, p := range pkgs {
		if p.New == "" {
			continue
		}
		changes[p.Path] = slices.DeleteFunc(SignatureChanges(p.OldSigs, p.NewSigs), func(name string) bool {
			return strings.HasPrefix(name, "type ")
		})
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(changes)), func(names []string) bool { return len(names) > 0 }) {
		return x.Replaced, nil
	}
	for _, p := range pkgs {
		if p.New == "" {
			continue
		}
		var err error
		if x.old[p.Path], err = readObject(p.Old, p.Path); err != nil {
			return nil, err
		}
		if x.new[p.Path], err = readObject(p.New, p.Path); err != nil {
			return nil, err
		}
	}
	for _, p := range pkgs {
		for _, name := range changes[p.Path] {
			f, why := x.symbol(p, name)
			if why != "" {
				x.Refused = append(x.Refused, Refusal{Func: f, Why: why})
				continue
			}
			if err := x.replace(f, f); err != nil {
				return nil, err
			}
		}
	}
	return x.Replaced, nil
}

// symbol returns the symbol of a changed function, name as in Signatures, and
// what speaks against replacing it if that is clear from its declaration.
func (x *replacer) symbol(p Package, name string) (sym, why string) {
	was, now := p.OldSigs[name], p.NewSigs[name]
	sym = symbolOf(x.new[p.Path].prefix, name, now)
	switch {
	case genericSignature(was) || genericSignature(now):
		return sym, "which is generic"
	case strings.HasPrefix(was, "*") != strings.HasPrefix(now, "*"):
		// The compiler makes the method with the other receiver, or none.
		return sym, "whose receiver was a pointer or became one"
	}
	cur, prev := x.new[p.Path].syms[sym], x.old[p.Path].syms[sym]
	if cur == nil || !symkind.IsText(cur.Kind) || cur.DupOK || prev == nil && p.Gone[sym].Kind != "func" || prev != nil && !symkind.IsText(prev.Kind) {
		return sym, "which has its code elsewhere (go:linkname or assembly)"
	}
	return sym, ""
}

// symbolOf returns the symbol of a function that is not generic. name and sig
// are as in the result of Signatures.
func symbolOf(prefix, name, sig string) string {
	typ, method, ok := strings.Cut(name, ".")
	switch {
	case !ok:
		return prefix + "." + name
	case strings.HasPrefix(sig, "*"):
		return prefix + ".(*" + typ + ")." + method
	}
	return prefix + "." + typ + "." + method
}

// genericSignature reports whether a function with type parameters, or a method
// of a type with some, has the signature sig.
func genericSignature(sig string) bool {
	recv, rest, _ := strings.Cut(sig, "func")
	return strings.Contains(recv, "[") || !strings.HasPrefix(rest, "()")
}

// refuse records that the changed function cause can't be replaced because of
// what is the matter with f, which is in R because of it.
func (x *replacer) refuse(cause, f, why string, by ...string) {
	if f != cause && f != cause+"-fm" { // that is the wrapper for x.cause as a value
		why, by = "called by %s, "+why, append([]string{f}, by...)
	}
	r := Refusal{cause, why, by}
	if !slices.ContainsFunc(x.Refused, func(q Refusal) bool { return q.Func == r.Func && q.Why == r.Why && slices.Equal(q.By, r.By) }) {
		x.Refused = append(x.Refused, r)
	}
}

const (
	asValue = "which %s uses as a value"
	running = "called by %s, which is still running"
)

// replace adds f to R, because of the changed function cause, with what follows
// from that.
func (x *replacer) replace(f, cause string) error {
	if x.has(f) {
		return nil
	}
	x.Funcs[f] = cause
	for _, path := range slices.Sorted(maps.Keys(x.old)) {
		o := x.old[path]
		for _, r := range sorted(o.refs[f]) {
			if err := x.referrer(o, r, f, cause); err != nil {
				return err
			}
		}
		for _, r := range sorted(o.refs[f+"·f"]) {
			x.refuse(cause, f, asValue, r.from)
		}
	}
	if x.past.Values[f] {
		x.refuse(cause, f, "which earlier code may still have as a value or in a closure")
	}
	for _, from := range slices.Sorted(maps.Keys(x.past.Calls)) {
		if !x.past.Calls[from][f] {
			continue
		}
		root := from
		for _, o := range x.old {
			if _, ok := o.syms[from]; ok {
				root = o.tree.root(from)
			}
		}
		if from == "main.main" {
			x.refuse(cause, f, running, from)
			continue
		}
		x.Leave[from] = cause
		if statement.MatchString(from) {
			continue // the function around it is in Calls as well
		}
		ok, err := x.redirected(root)
		if !ok && err == nil {
			err = x.replace(root, cause)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func sorted(refs []ref) []ref {
	return slices.SortedFunc(slices.Values(refs), func(a, b ref) int { return strings.Compare(a.from, b.from) })
}

// referrer decides what follows from a reference to f in the package o, as it is
// before the save. The calls in functions that stay are left to Objects, which
// knows what becomes of the closures.
func (x *replacer) referrer(o *object, r ref, f, cause string) error {
	s := o.syms[r.from]
	switch {
	case strings.HasPrefix(r.from, "type:"):
		typ := strings.TrimPrefix(r.from, "type:")
		m, ok := x.Methods[typ]
		if !ok {
			m = ReplacedMethods{Names: map[string]bool{}, Sets: MethodSets{Old: methods(s, o.syms)}}
			for _, n := range x.new {
				if now := n.syms[r.from]; now != nil {
					m.Sets.New = methods(now, n.syms)
				}
			}
			x.Methods[typ] = m
		}
		for name, code := range methodCode(s, o.syms) {
			if code[0] == f || code[1] == f {
				m.Names[name] = true
			}
		}
		return nil
	case strings.HasPrefix(r.from, "go:itab."):
		_, iface, _ := strings.Cut(r.from, ",")
		x.refuse(cause, f, "which the interface %s has", iface)
		return nil
	case r.from == f+"·f":
		// The value itself. The compiler writes one where it is used, and
		// replace looks for that.
		if len(o.refs[r.from]) == 0 {
			x.refuse(cause, f, "which is used as a value")
		}
		return nil
	case strings.HasSuffix(r.from, ".abi0"):
		x.refuse(cause, f, "which is called from assembly")
		return nil
	case isDict(r.from):
		x.refuse(cause, f, "which generic code uses")
		return nil
	case !symkind.IsText(s.Kind) || !r.call:
		x.refuse(cause, f, asValue, r.from)
		return nil
	}
	root := o.tree.root(r.from)
	switch {
	case root == f:
		return nil // calls itself
	case isInit(root, o.prefix) && (root == r.from || statement.MatchString(r.from)):
		x.refuse(cause, f, "called by %s, which only runs at startup", root)
		return nil
	case root == "main.main" && (root == r.from || o.tree.parent[r.from] == root && statement.MatchString(r.from)):
		x.refuse(cause, f, running, root)
		return nil
	case isInit(root, o.prefix):
		return nil
	}
	ok, err := x.redirected(root)
	if ok || err != nil {
		return err
	}
	return x.replace(root, cause)
}

// redirected reports whether f is a function that is written in the source,
// before the save and after it. If its code changes, a patch redirects it.
// Wrappers are none: those of a method have other arguments if the method does.
func (x *replacer) redirected(f string) (bool, error) {
	for _, o := range x.new {
		if s := o.syms[f]; s != nil && symkind.IsText(s.Kind) {
			return !s.DupOK && !strings.HasSuffix(f, ".abi0") || strings.Contains(f, "[") && x.declared(f), nil
		}
	}
	for _, p := range x.pkgs {
		if p.New != "" || !strings.HasPrefix(f, obj.PathToPrefix(p.Path)+".") {
			continue
		}
		if x.rest[p.Path] == nil {
			o, err := readObject(p.Old, p.Path)
			if err != nil {
				return false, err
			}
			x.rest[p.Path] = o
		}
		if s := x.rest[p.Path].syms[f]; s != nil && symkind.IsText(s.Kind) && !s.DupOK {
			return true, nil
		}
	}
	return false, nil
}

// declared reports whether f, an instance of a generic function or a method of a
// generic type, is declared in the source, and not a wrapper of another method.
func (x *replacer) declared(f string) bool {
	var sb strings.Builder
	depth := 0
	for _, c := range f {
		switch {
		case c == '[':
			depth++
		case c == ']':
			depth--
		case depth == 0:
			sb.WriteRune(c)
		}
	}
	for _, p := range x.pkgs {
		if name, ok := strings.CutPrefix(sb.String(), obj.PathToPrefix(p.Path)+"."); ok {
			name = strings.NewReplacer("(*", "", ")", "").Replace(name)
			if _, ok := p.NewSigs[name]; ok {
				return true
			}
		}
	}
	return false
}

// methodCode returns the functions of each method in the type descriptor s: the
// one an interface calls, with a pointer to the value, and the method itself. For
// a pointer type they are the same.
func methodCode(s *obj.ObjSymbol, syms map[string]*obj.ObjSymbol) map[string][2]string {
	pkg := ""
	at := map[int]string{} // by offset
	for _, r := range s.Reloc {
		at[r.Offset] = r.SymName
		if p, ok := strings.CutPrefix(r.SymName, importpath); ok {
			pkg = strings.TrimSuffix(p, ".")
		}
	}
	out := map[string][2]string{}
	for _, r := range s.Reloc {
		// An internal/abi.Method: the name, its type, and the two functions.
		if name := at[r.Offset-8]; r.Type == reloctype.R_METHODOFF && strings.HasPrefix(name, namedata) {
			out[methodName(syms[name], pkg)] = [2]string{r.SymName, at[r.Offset+4]}
		}
	}
	return out
}

// leave finds the functions of the old code o that call one of r.Funcs, and
// adds them to res.Leave. What has to be redirected so that those calls are not
// made again goes to changed, by its new name. closures has what matchClosures
// said about the old closures, by name: the new one, or "".
func (r *Replaced) leave(o, n *side, prefix string, closures map[string]string, res *Result, changed map[string]bool) {
	if r == nil || len(r.Funcs) == 0 {
		return
	}
	res.Leave = map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(o.syms)) {
		s := o.syms[name]
		if !symkind.IsText(s.Kind) {
			continue
		}
		called := ""
		for _, rel := range s.Reloc {
			if r.has(rel.SymName) {
				called = r.Funcs[rel.SymName]
			}
		}
		if called == "" {
			continue
		}
		owners, lost := o.owners(name, closures)
		if lost != "" {
			res.Refused = append(res.Refused, Refusal{called, "called by closures that %s made before", []string{o.tree.root(lost)}})
			continue
		}
		if slices.Contains(owners, "main.main") {
			res.Refused = append(res.Refused, Refusal{called, running, []string{"main.main"}})
			continue
		}
		for _, f := range owners {
			res.Leave[f] = called
			if _, inner := o.tree.parent[f]; !inner {
				closures[f] = f
			}
			if b := closures[f]; n.syms[b] != nil && !isInit(b, prefix) && !r.has(b) {
				changed[b] = true
			}
		}
	}
	for _, root := range res.Kept {
		if r.has(root) {
			res.Refused = append(res.Refused, Refusal{r.Funcs[root], "and closures that it made before would keep its old code", nil})
		}
	}
}

// owners returns the functions that have to be left for the code of name, a
// function of the old code, not to run any more, once nothing enters them:
// itself, or if it is part of the function around it, that one. closures is as
// in leave. If a closure can still run it, whatever is left, lost names that.
func (o *side) owners(name string, closures map[string]string) (owners []string, lost string) {
	for {
		parent, inner := o.tree.parent[name]
		if !inner {
			return append(owners, name), ""
		}
		if statement.MatchString(name) {
			owners = append(owners, name)
			// A defer in the body of a loop over a function runs when the
			// function around the loop returns.
			if outer := o.around(parent); outer != parent && !strings.Contains(name[len(parent):], "gowrap") {
				owners = append(owners, outer)
			}
		} else if to, known := closures[name]; known && to != "" {
			return append(owners, name), ""
		} else if !known || o.captures().lasting(o.syms[name]) {
			return nil, name
		}
		name = parent
	}
}

// around returns the function around the loop if name is the body of a loop over
// a function, which the compiler makes a closure, and otherwise name.
func (o *side) around(name string) string {
	for loopBody.MatchString(name) {
		parent, inner := o.tree.parent[name]
		if !inner {
			break
		}
		name = parent
	}
	return name
}

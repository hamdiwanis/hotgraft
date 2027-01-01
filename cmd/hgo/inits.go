package main

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/diff"
)

// A new variable whose initial value has to be computed (var cache =
// newCache()) gets it while the patch is applied, and so does one that the
// program has if its computed value is another one now. The package is compiled
// with a function that does that (internal/diff/inits.go). For the proof that a
// start of the program would do nothing else that is new, so is the code before
// the change.

// computes reports whether e may need that: a start would compute the value of a
// variable that it did not, or in another way, or from another value. What the
// running code is has to be known.
func (e edit) computes() bool {
	return e.c.s.sources != nil && (e.d.OnlyInit || len(e.d.Warnings) == 0 && len(e.ofInit()) > 0)
}

// ofInit returns the variables whose value the compiler lays out, before or after
// the save, and that others are computed from. They are treated like these.
func (e edit) ofInit() []string {
	return slices.DeleteFunc(slices.Clone(e.d.InInit), func(name string) bool {
		return !slices.ContainsFunc(e.d.Values, func(v diff.Value) bool { return v.Name == name })
	})
}

// initsOf finds out what to call for the variables in e, and compiles it:
// e.c.inits and e.c.initObject. overrides are the objects of the program's
// packages after the save, and all, sessions and once are as for checkValues.
// others are those in once that the initialization of no package leads to. It ends
// early if ctx does.
func initsOf(ctx context.Context, cores int, e edit, overrides map[string]string, all []edit, sessions []*session, once, others []string) error {
	c := e.c
	in, object, err := newInits(ctx, cores, e, overrides, all, sessions, others)
	var use *diff.InitUse
	var again *diff.AgainError
	var used *diff.StartupUse
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case reasons(err) != nil:
		return err
	case errors.As(err, &use):
		if in != nil && slices.ContainsFunc(use.Vars, func(v string) bool { return slices.Contains(in.Again(), v) }) {
			return needsRestart("initial value changed, and computing the new one uses " + shortName(use.Name) + ", " + use.Why + ": " + names(use.Vars))
		}
		return needsRestart("new global set by init, and it uses " + shortName(use.Name) + ", " + use.Why + ": " + names(use.Vars))
	case errors.As(err, &used):
		return needsRestart("initial value changed, and " + startupCode(used.By) + " may have used the old one: " + shortName(used.Name))
	case errors.As(err, &again):
		if again.Of != "" && !slices.Contains(again.Vars, again.Of) {
			return needsRestart("initial value is computed from " + shortName(again.Of) + ", which changed, and " + again.Why + ": " + names(again.Vars))
		}
		return needsRestart("initial value changed, and " + again.Why + ": " + names(again.Vars))
	case err != nil:
		details("%s: no patch for the initial values: %v", shortName(c.res.PkgPath), err)
		why := warnings(e.d)
		if r := reasons(checkValues(e, e.d.Values, all, sessions, once)); len(r) > 0 {
			why = sortedOnce(append(why, r...))
		}
		if len(why) == 0 {
			why = []string{"initial value changed: " + names(e.ofInit())}
		}
		return needsRestart(why...)
	}
	c.inits, c.initObject = in.Run, object
	return nil
}

// dropInit takes the variables of ofInit out of those that the agent gets the new
// value of: e.c.inits sets those with another one. The value of a large map looks
// like another one to the compiler if the map only has another number.
func (e edit) dropInit() {
	if of := e.ofInit(); e.computes() {
		e.d.Values = slices.DeleteFunc(e.d.Values, func(v diff.Value) bool { return slices.Contains(of, v.Name) })
	}
}

func newInits(ctx context.Context, cores int, e edit, overrides map[string]string, all []edit, sessions []*session, once []string) (*diff.Inits, string, error) {
	c := e.c
	running := map[string]string{} // the packages' objects before the save
	for _, s := range sessions {
		if !s.cgo && !s.added && s.importPath != "" {
			running[s.importPath] = s.base
		}
	}
	type result struct {
		diff.Compilation
		err error
	}
	compile := func(sources map[string][]byte, archives, overrides map[string]string) (r result) {
		r.File, r.err = c.res.Variant(ctx, func(dir string) (out map[string][]byte, err error) {
			out, r.Inits, err = diff.Initializers(sources, dir)
			return out, err
		}, archives, overrides, max(1, cores/2))
		return r
	}
	old := make(chan result, 1)
	compileOld := func() { old <- compile(c.s.sources, c.s.archives, running) }
	if cores > 1 {
		go compileOld()
	} else {
		compileOld()
	}
	after := compile(c.res.Sources, c.res.Archives, overrides)
	before := <-old
	if err := errors.Join(before.err, after.err); err != nil {
		return nil, "", err
	}
	in, err := diff.NewInits(before.Compilation, after.Compilation, c.res.PkgPath, e.d)
	if err != nil {
		return nil, "", err
	}

	around := &diff.Around{
		Objects: map[string]string{}, Before: map[string]string{}, Importing: map[string]string{}, Beside: map[string]string{},
		Uses: diff.Pointers{}, Near: diff.Pointers{}, Self: diff.Pointers{}, Behind: map[string]bool{}, Patched: map[string]bool{}, Once: once,
	}
	around.Errors = diff.MadeErrors(c.s.sources)
	now := diff.MadeErrors(c.res.Sources)
	maps.DeleteFunc(around.Errors, func(v string, _ bool) bool { return !now[v] })
	var without []string
	for _, s := range sessions {
		around.Uses.Merge(s.pointers)
		if s == c.s || s.imported[c.s.importPath] {
			around.Near.Merge(s.pointers)
		}
		if s == c.s {
			around.Self.Merge(s.pointers)
			around.Self.Merge(c.pointers)
		}
		maps.Copy(around.Behind, s.behind)
		maps.Copy(around.Patched, s.patched)
	}
	saved := map[string]*diff.Result{}
	for _, e := range all {
		around.Uses.Merge(e.c.pointers)
		if e.c.s == c.s || e.c.s.imported[c.s.importPath] || slices.Contains(e.c.res.Imports, c.s.importPath) {
			around.Near.Merge(e.c.pointers)
		}
		for _, v := range e.d.Behind {
			around.Behind[v] = true
		}
		if saved[e.c.res.PkgPath] = e.d; e.c.s.added {
			saved[e.c.res.PkgPath] = nil
		}
	}
	var again []string // of the packages that it imports: those come first
	for _, s := range imports(c.s, sessions) {
		if s.cgo {
			without = append(without, s.importPath)
			continue
		}
		around.Objects[s.importPath] = overrides[s.importPath]
		if o := running[s.importPath]; o != "" {
			around.Before[s.importPath] = o
		}
		if i := slices.IndexFunc(all, func(e edit) bool { return e.c.s == s }); i >= 0 {
			for _, in := range all[i].c.inits {
				for _, a := range in.Again {
					again = append(again, a.Name)
				}
			}
		}
	}
	if err := in.Depend(around); err != nil {
		return nil, "", err
	}
	if !in.OnlyNew() {
		if err := lookAround(around, in, e, overrides, all, sessions); err != nil {
			return nil, "", err
		}
		if err := in.CheckAgain(around); err != nil {
			return in, "", err
		}
	}
	return in, after.File, diff.CheckInits(around.Objects, without, c.res.PkgPath, after.Compilation, in.Run, saved, around.Uses, around.Types, again...)
}

// lookAround completes around for variables that the program has.
func lookAround(around *diff.Around, in *diff.Inits, e edit, overrides map[string]string, all []edit, sessions []*session) error {
	c := e.c
	if c.relayout != nil && len(c.relayout.Relaid()) > 0 {
		// The old values, and the new ones, can be of types whose layout changes.
		return errors.New("types change in the same save")
	}
	if i := slices.IndexFunc(in.Again(), func(v string) bool { return slices.Contains(c.s.builder.Flags.LinkVars, v) }); i >= 0 {
		return errors.New("-ldflags -X sets " + in.Again()[i])
	}
	for _, s := range sessions {
		switch {
		case !around.Uses.Generic():
		case s.cgo || s.added:
		default:
			types, err := diff.Instances(s.base, s.pkgPath)
			if err != nil {
				return err
			}
			around.Uses.Merge(types)
		}
	}
	for _, s := range importing(c.s, sessions) {
		pkg, object := s.pkgPath, s.base
		if i := slices.IndexFunc(all, func(e edit) bool { return e.c.s == s }); i >= 0 {
			pkg, object = all[i].c.res.PkgPath, all[i].c.res.Object
		}
		for _, t := range imports(s, sessions) { // what it calls is not unknown then
			if object, ok := objectOf(t, all); ok && around.Objects[t.importPath] == "" && t != c.s {
				around.Beside[t.pkgPath] = object
			}
		}
		switch {
		case s == c.s || s.added:
		case s.cgo:
			for _, v := range in.Again() {
				return needsRestart("initial value changed, and " + shortName(s.importPath) + " may have used the old one at startup (it uses cgo): " + shortName(v))
			}
		default:
			around.Importing[pkg] = object
		}
	}
	archives := maps.Clone(c.res.Archives)
	if archives == nil {
		archives = map[string]string{}
	}
	maps.Copy(archives, overrides)
	var err error
	if around.Types, err = diff.TypesIn(c.res.Sources, c.res.PkgPath, archives); err != nil {
		return err
	}
	// by returns the running code of a package.
	by := func(pkgPath string) *session {
		if i := slices.IndexFunc(sessions, func(s *session) bool { return s.pkgPath == pkgPath && !s.added }); i >= 0 {
			return sessions[i]
		}
		return &session{}
	}
	around.Captures = func(pkgPath string) diff.Captures {
		if s := by(pkgPath); s.captures != nil {
			return s.captures()
		}
		return nil
	}
	around.Leaks = func(pkgPath string) diff.Leaks {
		if s := by(pkgPath); s.leaks != nil {
			return s.leaks()
		}
		return diff.Leaks{}
	}
	return nil
}

// imports returns the sessions of the packages that s imports, directly or not.
func imports(s *session, sessions []*session) []*session {
	todo := slices.Clone(s.imports)
	seen := map[string]bool{}
	var out []*session
	for len(todo) > 0 {
		pkg := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		for _, t := range sessions {
			if t.importPath == pkg {
				out = append(out, t)
				todo = append(todo, t.imports...)
			}
		}
	}
	return out
}

// vars returns the names of the variables that e sets.
func (e edit) vars() []string {
	names := varsOf(e.d)
	for _, in := range e.c.inits {
		names = append(names, in.Vars...)
	}
	return names
}

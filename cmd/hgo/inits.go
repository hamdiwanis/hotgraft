package main

import (
	"context"
	"errors"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A new variable whose initial value has to be computed (var cache =
// newCache()) gets it while the patch is applied. The package is compiled with
// a function that does that (internal/diff/inits.go). For the proof that a
// start of the program would do nothing else that is new, so is the code before
// the change.

// initsOf finds out what to call for the new variables in e, and compiles it:
// e.c.inits and e.c.initObject. overrides are the objects of the program's
// packages after the save, and all and sessions are as for checkValues. It ends
// early if ctx does.
func initsOf(ctx context.Context, cores int, e edit, overrides map[string]string, all []edit, sessions []*session) error {
	c := e.c
	inits, object, err := newInits(ctx, cores, e, overrides, all, sessions)
	var use *diff.InitUse
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &use):
		return needsRestart("new global set by init, and it uses " + shortName(use.Name) + ", " + use.Why + ": " + names(use.Vars))
	case err != nil:
		details("%s: no patch for the new variables: %v", shortName(c.res.PkgPath), err)
		return needsRestart(warnings(e.d)...)
	}
	c.inits, c.initObject = inits, object
	return nil
}

func newInits(ctx context.Context, cores int, e edit, overrides map[string]string, all []edit, sessions []*session) ([]proto.Init, string, error) {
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
	inits, err := diff.NewInits(before.Compilation, after.Compilation, c.res.PkgPath, e.d)
	if err != nil {
		return nil, "", err
	}

	objects := map[string]string{}
	var without []string
	uses := diff.Pointers{}
	for _, s := range sessions {
		uses.Merge(s.pointers)
	}
	saved := map[string]*diff.Result{}
	for _, e := range all {
		uses.Merge(e.c.pointers)
		if saved[e.c.res.PkgPath] = e.d; e.c.s.added {
			saved[e.c.res.PkgPath] = nil
		}
	}
	for _, s := range imports(c.s, sessions) {
		if s.cgo {
			without = append(without, s.importPath)
		} else {
			objects[s.importPath] = overrides[s.importPath]
		}
	}
	return inits, after.File, diff.CheckInits(objects, without, c.res.PkgPath, after.Compilation, inits, saved, uses)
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

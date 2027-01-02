package main

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A variable whose initial value changed can be set in the running program
// (internal/diff/values.go), but not if something that runs at startup is
// computed from it: startup does not run again. That can be in any package of
// the program that can use the variable. Neither can it be told, for a value
// that shrinks, what code does that has a pointer to the variable, or that is no
// longer in the source; or, for a slice, whether a pointer to an element of the
// old array is kept somewhere.

// checkValues returns why variables of e can't get their new values, if so: those
// in values, which are in e.d. all are the changes of the save, and sessions the packages of the program.
// once are functions that ran like startup code, and that do not run again.
func checkValues(e edit, values []diff.Value, all []edit, sessions []*session, once []string) error {
	c := e.c
	if len(values) == 0 {
		return nil
	}
	var why []string
	objects := map[string]string{} // by package, as they are after the save
	for _, s := range importing(c.s, sessions) {
		pkg, object := s.pkgPath, s.base
		if i := slices.IndexFunc(all, func(e edit) bool { return e.c.s == s }); i >= 0 {
			pkg, object = all[i].c.res.PkgPath, all[i].c.res.Object
		}
		switch {
		case s.cgo:
			// There is no object of it.
			for _, v := range values {
				why = append(why, "initial value changed, and "+shortName(s.importPath)+" may have used the old one at startup (it uses cgo): "+shortName(v.Name))
			}
			return needsRestart(why...)
		case s.added:
			// It did not run at startup.
		default:
			objects[pkg] = object
		}
	}
	imported := map[string]string{}
	for pkg := range objects {
		if i := slices.IndexFunc(sessions, func(s *session) bool { return s.pkgPath == pkg }); i >= 0 {
			for _, s := range imports(sessions[i], sessions) {
				if object, ok := objectOf(s, all); ok && objects[s.pkgPath] == "" {
					imported[s.pkgPath] = object
				}
			}
		}
	}
	startup, err := diff.StartupOf(objects, imported, once...)
	if err != nil {
		return err
	}
	pointers, behind := pointersTo(c.s, all, sessions)
	for _, v := range values {
		if by, ok := startup.Uses(v); ok {
			why = append(why, "initial value changed, and "+startupCode(by)+" may have used the old one: "+shortName(v.Name))
		} else if v.Shrinks && (v.Shared() || pointers.To(v)) {
			why = append(why, "initial value got shorter, and code has a pointer to it: "+shortName(v.Name))
		} else if v.Shrinks && behind[v.Name] {
			why = append(why, "initial value got shorter, and code that is no longer in the source may still use it: "+shortName(v.Name))
		} else if v.Moved() && pointers.ToElement(v) {
			why = append(why, "initial value changed, and code has a pointer to an element: "+shortName(v.Name))
		}
	}
	if len(why) > 0 {
		return needsRestart(why...)
	}
	return nil
}

// objectOf returns the object of a package after the save, if it has one.
func objectOf(s *session, all []edit) (object string, ok bool) {
	if i := slices.IndexFunc(all, func(e edit) bool { return e.c.s == s }); i >= 0 {
		return all[i].c.res.Object, true
	}
	return s.base, !s.cgo && !s.added && s.base != ""
}

// pointersTo returns the pointers in code that can have one to a variable of s,
// and the variables that code uses which is no longer in the source. all and
// sessions are as for checkValues.
func pointersTo(s *session, all []edit, sessions []*session) (diff.Pointers, map[string]bool) {
	pointers, behind := diff.Pointers{}, map[string]bool{}
	for _, t := range sessions {
		maps.Copy(behind, t.behind)
		if t == s || t.imported[s.importPath] {
			pointers.Merge(t.pointers)
		}
	}
	for _, e := range all {
		pointers.Merge(e.c.pointers)
		for _, v := range e.d.Behind {
			behind[v] = true
		}
	}
	return pointers, behind
}

// importing returns s and the sessions of the packages that import it, directly
// or not.
func importing(s *session, sessions []*session) []*session {
	out := []*session{s}
	for i := 0; i < len(out); i++ {
		for _, t := range sessions {
			if slices.Contains(t.imports, out[i].importPath) && !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// startupCode describes an init function, by its symbol: PKG.init sets the
// variables of a package, PKG.init.0 is the first func init in it. Others are
// those that checkValues is given.
func startupCode(sym string) string {
	i := strings.LastIndex(sym, ".init")
	if i < 0 || strings.Trim(sym[i+len(".init"):], ".0123456789") != "" {
		return shortName(sym) + ", which runs only once,"
	}
	pkg, large := strings.CutSuffix(sym[:i], ".map")
	if large || sym[i:] == ".init" {
		return "the initialization of variables in " + shortName(pkg)
	}
	return "an init function in " + shortName(pkg)
}

// valuesOf returns what the agent needs to know to set the variables in d.
func valuesOf(d *diff.Result) []proto.Value {
	var values []proto.Value
	for _, v := range d.Values {
		values = append(values, v.Value)
	}
	return values
}

// varsOf returns the names of the variables that d sets.
func varsOf(d *diff.Result) []string {
	var names []string
	for _, v := range d.Values {
		names = append(names, v.Name)
	}
	return names
}

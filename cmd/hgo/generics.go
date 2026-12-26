package main

import (
	"maps"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/goloader"
)

// genericTypes are the generic types that the program may have an instance of,
// as diff.GenericTypes returns them. One that is gone from the source stays: the
// program may still have values of it when it comes back.
type genericTypes map[string]map[string]string

// changed returns why the program has to restart for what is different in now.
// pkgPath returns the name of a package in symbols. structs are the symbol names
// of those types that -struct-fields can handle; they are in why too without it.
func (g genericTypes) changed(now genericTypes, pkgPath func(importPath string) string, structFields bool) (why, structs []string) {
	for _, pkg := range slices.Sorted(maps.Keys(now)) {
		for _, name := range slices.Sorted(maps.Keys(now[pkg])) {
			if was, ok := g[pkg][name]; ok && was != now[pkg][name] {
				if structFields && diff.StructChanged(was, now[pkg][name]) {
					structs = append(structs, goloader.PathToPrefix(pkgPath(pkg))+"."+name)
					continue
				}
				why = append(why, "type changed: "+shortName(pkgPath(pkg)+"."+name))
			}
		}
	}
	return why, structs
}

// add records that the program has the code now is from.
func (g *genericTypes) add(now genericTypes) {
	if *g == nil {
		*g = genericTypes{}
	}
	for pkg, types := range now {
		if (*g)[pkg] == nil {
			(*g)[pkg] = map[string]string{}
		}
		maps.Copy((*g)[pkg], types)
	}
}

// genericTypes returns those of the program with the new code in all.
func (r *runner) genericTypes(all []*compiled) genericTypes {
	pkgs := map[string]*diff.Generics{}
	for _, s := range r.sessions {
		if s.generics != nil { // with a build.CgoError, every change to what it imports restarts
			pkgs[s.importPath] = s.generics
		}
	}
	for _, c := range all {
		pkgs[c.res.ImportPath] = c.generics
	}
	return diff.GenericTypes(pkgs)
}

// pkgPath returns the name that a package of the program has in symbols.
func (r *runner) pkgPath(importPath string) string {
	for _, s := range r.sessions {
		if s.importPath == importPath && s.pkgPath != "" {
			return s.pkgPath
		}
	}
	return importPath
}

// genericTypes returns those of the package, for hgo patch.
func (c *compiled) genericTypes() genericTypes {
	var open []string
	if c.res.PkgPath != "main" {
		open = append(open, c.res.ImportPath) // what the others use is not known here
	}
	return diff.GenericTypes(map[string]*diff.Generics{c.res.ImportPath: c.generics}, open...)
}

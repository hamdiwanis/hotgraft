package diff

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// Startup is the code that runs, or may run, when a program starts, before its
// main function: the init functions of its packages, the initial values they
// compute, and what those call. What that code made of a variable stays as it
// is when the variable gets another value.
//
// It is found from what the symbols of the objects refer to (runs.go). That
// can't tell which function value a call runs. So if startup code calls any, a
// function counts as called if startup code refers to it, directly or through
// data, and so does a method if startup code puts a value of its type in an
// interface.
type Startup struct {
	by map[string]string // the init function that reaches a symbol
}

// NewStartup reads the objects of a program's packages, by package path. Only
// what those packages contain is looked at. more are functions that ran only
// once too, by symbol, such as TestMain in a program of hgo test.
func NewStartup(objects map[string]string, more ...string) (*Startup, error) {
	return StartupOf(objects, nil, more...)
}

// StartupOf is NewStartup for a part of a program. imported are packages that
// those in objects import. Their own initialization comes earlier and can't have
// to do with a variable that is asked for, but what it calls of them is not
// unknown.
func StartupOf(objects, imported map[string]string, more ...string) (*Startup, error) {
	all := maps.Clone(imported)
	if all == nil {
		all = map[string]string{}
	}
	maps.Copy(all, objects)
	code, err := readCode(all)
	if err != nil {
		return nil, err
	}
	var roots []string
	for pkg := range objects {
		prefix := obj.PathToPrefix(pkg)
		for name := range code {
			if isInit(name, prefix) {
				roots = append(roots, name)
			}
		}
	}
	slices.Sort(roots)
	return &Startup{code.runs(append(roots, more...), nil).by}, nil
}

// code is the symbols of several packages.
type code map[string]*obj.ObjSymbol

func readCode(objects map[string]string) (code, error) {
	all := code{}
	for _, pkg := range slices.Sorted(maps.Keys(objects)) {
		syms, err := readSymbols(objects[pkg], pkg)
		if err != nil {
			return nil, err
		}
		prefix := obj.PathToPrefix(pkg) + "."
		for name, sym := range syms {
			// Of what is in several of them, all copies are the same, but one
			// of the package itself has all that belongs to it.
			if _, ok := all[name]; !ok || strings.HasPrefix(name, prefix) {
				all[name] = sym
			}
		}
	}
	return all, nil
}

// uses returns what a symbol may use, call or lead to.
func (c code) uses(name string) []string {
	refs, methods := c.refs(name)
	return append(refs, methods...)
}

// refs returns the same in two parts: methods has those that the program finds
// through the descriptor of a type.
func (c code) refs(name string) (refs, methods []string) {
	sym, ok := c[name]
	if !ok || strings.HasPrefix(name, "go:string.") {
		return nil, nil
	}
	for _, r := range sym.Reloc {
		switch {
		case r.SymName == "":
		case r.Type == reloctype.R_USEIFACE:
			// A value of the type becomes an interface here.
			methods = append(methods, c.methods(r.SymName)...)
		case strings.HasPrefix(r.SymName, "type:"), r.Type == reloctype.R_KEEP, r.Type == reloctype.R_INITORDER:
			// Allocating a value uses its type too.
		default:
			refs = append(refs, r.SymName)
		}
	}
	return refs, methods
}

// methods returns the methods of a type.
func (c code) methods(name string) []string {
	sym, ok := c[name]
	if !ok {
		return nil
	}
	var out []string
	for _, r := range sym.Reloc {
		if t, ok := c[r.SymName]; ok && symkind.IsText(t.Kind) {
			out = append(out, r.SymName)
		}
	}
	return out
}

// Uses reports whether startup code may use the variable of v, or what the
// compiler made for its new value, and which of the functions that NewStartup
// begins with leads to that.
func (s *Startup) Uses(v Value) (by string, ok bool) {
	for _, name := range append([]string{v.Name}, v.data...) {
		if by, ok := s.by[name]; ok {
			return by, true
		}
	}
	return "", false
}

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
// It is found from what the symbols of the objects refer to. That can't tell
// what a function value or an interface is used for, so a function counts as
// called if startup code refers to it, directly or through data, and so does a
// method if startup code puts a value of its type in an interface.
type Startup struct {
	syms map[string]*obj.ObjSymbol
	by   map[string]string // the init function that reaches a symbol
}

// NewStartup reads the objects of a program's packages, by package path. Only
// what those packages contain is looked at. more are functions that ran only
// once too, by symbol, such as TestMain in a program of hgo test.
func NewStartup(objects map[string]string, more ...string) (*Startup, error) {
	s := &Startup{syms: map[string]*obj.ObjSymbol{}, by: map[string]string{}}
	var roots []string
	for _, pkg := range slices.Sorted(maps.Keys(objects)) {
		syms, err := readSymbols(objects[pkg], pkg)
		if err != nil {
			return nil, err
		}
		prefix := obj.PathToPrefix(pkg)
		for name, sym := range syms {
			if _, ok := s.syms[name]; !ok {
				s.syms[name] = sym // of the others, all copies are the same
			}
			if isInit(name, prefix) {
				roots = append(roots, name)
			}
		}
	}
	slices.Sort(roots)
	for _, r := range append(roots, more...) {
		s.visit(r, r)
	}
	return s, nil
}

func (s *Startup) visit(name, root string) {
	todo := []string{name}
	for len(todo) > 0 {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if _, ok := s.by[name]; ok {
			continue
		}
		s.by[name] = root
		sym, ok := s.syms[name]
		if !ok || strings.HasPrefix(name, "go:string.") {
			continue
		}
		for _, r := range sym.Reloc {
			switch {
			case r.SymName == "":
			case r.Type == reloctype.R_USEIFACE:
				// A value of the type becomes an interface here.
				for _, m := range s.methods(r.SymName) {
					todo = append(todo, m)
				}
			case strings.HasPrefix(r.SymName, "type:"), r.Type == reloctype.R_KEEP, r.Type == reloctype.R_INITORDER:
				// Allocating a value uses its type too.
			default:
				todo = append(todo, r.SymName)
			}
		}
	}
}

// methods returns the methods of a type.
func (s *Startup) methods(name string) []string {
	sym, ok := s.syms[name]
	if !ok {
		return nil
	}
	var out []string
	for _, r := range sym.Reloc {
		if t, ok := s.syms[r.SymName]; ok && symkind.IsText(t.Kind) {
			out = append(out, r.SymName)
		}
	}
	return out
}

// Uses reports whether startup code may use the variable of v, or what the
// compiler made for its new value, and which of the functions
// that NewStartup begins with leads to that.
func (s *Startup) Uses(v Value) (by string, ok bool) {
	for _, name := range append([]string{v.Name}, v.data...) {
		if by, ok := s.by[name]; ok {
			return by, true
		}
	}
	return "", false
}

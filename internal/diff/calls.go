package diff

import (
	"bytes"
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// Refs are the functions that the code of a function names. Data in the object,
// such as a table of functions or what makes a type an interface, is there too,
// with Values only.
type Refs struct {
	Calls  []string // that it calls directly
	Values []string // that it uses in another way: functions, closures, and data that names functions
	Data   bool
}

// Calls returns what each function in an object of package pkgPath calls.
// Calls of methods through an interface, and of function values, are not
// among them: the code does not say what they call.
func Calls(file, pkgPath string) (map[string]Refs, error) {
	syms, err := readSymbols(file, pkgPath)
	if err != nil {
		return nil, err
	}
	out := map[string]Refs{}
	for name, s := range syms {
		text := symkind.IsText(s.Kind)
		if !text && !namesFuncs(name, s) {
			continue
		}
		r := Refs{Data: !text}
		for _, rel := range s.Reloc {
			t := syms[rel.SymName]
			if f, ok := strings.CutSuffix(rel.SymName, "·f"); ok {
				r.Values = append(r.Values, f)
			} else if !text || t != nil && !symkind.IsText(t.Kind) {
				r.Values = append(r.Values, rel.SymName)
			} else {
				r.Calls = append(r.Calls, rel.SymName) // or a variable of another package
			}
		}
		slices.Sort(r.Calls)
		slices.Sort(r.Values)
		r.Calls, r.Values = slices.Compact(r.Calls), slices.Compact(r.Values)
		out[name] = r
	}
	return out, nil
}

// namesFuncs reports whether a symbol is data that can lead to a function that
// someone calls. A type is not, although it has a table of its methods: nearly
// all code uses types.
func namesFuncs(name string, s *obj.ObjSymbol) bool {
	return len(s.Reloc) > 0 && !strings.HasPrefix(name, "type:") && !strings.HasSuffix(name, "·f") && !strings.HasPrefix(name, "gclocals")
}

// Vars returns the package-level variables in an object of package pkgPath,
// with their sizes.
func Vars(file, pkgPath string) (map[string]int64, error) {
	syms, err := readSymbols(file, pkgPath)
	if err != nil {
		return nil, err
	}
	prefix := obj.PathToPrefix(pkgPath) + "."
	out := map[string]int64{}
	for name, s := range syms {
		// What the compiler makes has another dot (app..stmp_0).
		if v, ok := strings.CutPrefix(name, prefix); ok && !strings.Contains(v, ".") && s.Size > 0 && isVar(s.Kind) {
			out[name] = s.Size
		}
	}
	return out, nil
}

func isVar(kind int) bool {
	return symkind.IsData(kind) || symkind.IsNoPtrData(kind) || symkind.IsBss(kind) || kind == symkind.SNOPTRBSS
}

// Moved returns the functions in files whose names end in suffix that are the
// same in two objects of package pkgPath, but on other lines.
func Moved(oldFile, newFile, pkgPath, suffix string) ([]string, error) {
	before, err := readSymbols(oldFile, pkgPath)
	if err != nil {
		return nil, err
	}
	after, err := readSymbols(newFile, pkgPath)
	if err != nil {
		return nil, err
	}
	prefix := obj.PathToPrefix(pkgPath) + "."
	var out []string
	for name, a := range after {
		b := before[name]
		if b == nil || b.Func == nil || a.Func == nil || a.DupOK || !strings.HasPrefix(name, prefix) || isInit(name, strings.TrimSuffix(prefix, ".")) ||
			!symkind.IsText(a.Kind) || !symkind.IsText(b.Kind) || len(a.Func.File) == 0 || !strings.HasSuffix(a.Func.File[0], suffix) {
			continue
		}
		if a.Func.StartLine != b.Func.StartLine || !bytes.Equal(a.Func.PCLine, b.Func.PCLine) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Once returns the functions that run once in a program whose functions are
// refs, by symbol, each with the one that calls it, or "" for those that
// nothing calls: main, package initialization, and what the code gives to
// sync.Once, sync.OnceFunc, sync.OnceValue and sync.OnceValues. Then come those
// that they call directly, and the closures in them, whatever calls those.
// prefixes are the symbol prefixes of the packages.
//
// maybe has the functions that these can call too, but in a way that the code
// does not tell: as a value, or as the method of an interface.
func Once(refs map[string]Refs, prefixes []string) (once, maybe map[string]string) {
	var todo []string
	reach := func(by map[string]string, name, from string) {
		if _, ok := refs[name]; !ok {
			return // of another package, or nothing that leads to a function
		}
		if _, ok := by[name]; !ok {
			by[name] = from
			todo = append(todo, name)
		}
	}
	// By name, so that the result is the same each time.
	all := slices.Sorted(maps.Keys(refs))
	inside := func(by map[string]string, name string) { // closures
		i, _ := slices.BinarySearch(all, name+".")
		for ; i < len(all) && strings.HasPrefix(all[i], name+"."); i++ {
			if !refs[all[i]].Data {
				reach(by, all[i], name)
			}
		}
	}
	once = map[string]string{}
	for _, name := range all {
		r := refs[name]
		if r.Data {
			continue
		}
		if name == "main.main" || slices.ContainsFunc(prefixes, func(p string) bool { return isInit(name, p) }) {
			reach(once, name, "")
		}
		if slices.ContainsFunc(r.Calls, runsOnce) {
			for _, f := range r.Values {
				if !refs[f].Data {
					reach(once, f, "")
				}
			}
			// A closure with variables is made from its code.
			for _, f := range r.Calls {
				if strings.HasPrefix(f, name+".") {
					reach(once, f, "")
				}
			}
		}
	}
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		for _, f := range refs[name].Calls {
			reach(once, f, name)
		}
		inside(once, name)
	}

	maybe = map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(once)) {
		for _, f := range refs[name].Values {
			reach(maybe, f, name)
		}
	}
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		for _, f := range slices.Concat(refs[name].Calls, refs[name].Values) {
			reach(maybe, f, name)
		}
		if !refs[name].Data {
			inside(maybe, name)
		}
	}
	maps.DeleteFunc(maybe, func(f, _ string) bool {
		_, ok := once[f]
		return ok || refs[f].Data
	})
	return once, maybe
}

func runsOnce(name string) bool {
	return name == "sync.(*Once).Do" || name == "sync.OnceFunc" || strings.HasPrefix(name, "sync.OnceValue")
}

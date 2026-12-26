package diff

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// A function that passes on the address of a variable leaves the variable on
// its stack, if the compiler sees that the functions it calls let go of the
// address before they return. An edit can make one of them keep it. A caller
// compiled before that then leaves a pointer to its stack behind.
//
// Callers are compiled again and patched with the function. What remains is
// their old code: calls that began before the patch, and closures and functions
// that keep their code because nothing takes over from them. Escapes finds the
// old code that calls such a function. The patch is right if at the moment it
// takes effect no goroutine is in that code, and nothing leads there after it:
// then all calls are made by the new code, which has the variables on the heap.
//
// The moment has to be that of the redirects. Before it, goroutines can still
// get into the old code, and after it, that code would call the new function.
// Leaving it later (replace.go) is no good here, and patching the callers first
// would run them with the old function for a while, which no build does.

// Remains is what the old code of functions calls, by the present name of the
// function.
type Remains map[string]Code

// Code is what old code calls.
type Code struct {
	// Running is what can only be called while a goroutine is in an old copy of
	// the function: what enters it now runs newer code.
	Running []string `json:",omitempty"`
	Held    []string `json:",omitempty"` // what can be called at any time
}

func (p Remains) add(name string, c Code) {
	was := p[name]
	p[name] = Code{joined(was.Running, c.Running), joined(was.Held, c.Held)}
}

func joined(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// calls returns the functions that name calls or refers to, also through the
// wrappers the compiler makes, and those: one for a method of an embedded field
// makes way for the type's own (Result.Wrappers). If into is not nil, those that the closures it
// approves call count too.
func (s *side) calls(name string, into func(closure string) bool) []string {
	seen := map[string]bool{}
	var out []string
	var visit func(name string)
	visit = func(name string) {
		for _, r := range s.syms[name].Reloc {
			f := strings.TrimSuffix(r.SymName, "·f")
			if f == "" || seen[f] || strings.HasPrefix(f, "type:") || strings.HasPrefix(f, "go:") || strings.HasPrefix(f, "runtime.") {
				continue
			}
			seen[f] = true
			t, here := s.syms[f]
			if here && !symkind.IsText(t.Kind) {
				continue
			}
			_, own := s.fp[f]
			if !own || s.wrapper(f) == "" {
				out = append(out, f)
			}
			_, closure := s.tree.parent[f]
			if here && (!own || strings.HasSuffix(f, "-fm") || closure && into != nil && into(f)) {
				visit(f)
			}
		}
	}
	visit(name)
	return out
}

// shares reports whether the closure name can hold the address of a variable
// on the stack of the function around it. The compiler puts what a closure on
// the heap refers to there too.
func (s *side) shares(name string) bool {
	if kind := s.wrapper(name); kind != "" {
		return kind == "deferwrap"
	}
	kind, vars := s.captures().kind(s.syms[name])
	return kind != "heap" && (kind == "" || vars)
}

// wrapper returns deferwrap or gowrap if name is what the compiler makes of a
// defer or go statement.
func (s *side) wrapper(name string) string {
	if _, ok := s.tree.parent[name]; ok {
		if m := closureStep.FindStringSubmatch(name); strings.HasSuffix(m[1], "wrap") {
			return m[1]
		}
	}
	return ""
}

// kind returns where the closure s is, as in its description, and if it
// captures variables; "" if that is unknown.
func (c Captures) kind(s *obj.ObjSymbol) (kind string, vars bool) {
	d, _ := c.of(s)
	n := 0
	for _, k := range []string{"heap", "stack", "direct"} {
		if strings.HasPrefix(d, k+" ") {
			kind = k
		}
		n += strings.Count(d, k+" ")
	}
	if n != 1 { // there are others on the same line
		return "", true
	}
	return kind, !strings.HasSuffix(d, "[]")
}

// now returns what the old function name is now, "" if nothing took over.
func (r *Result) now(name string) string {
	if to, ok := r.pairs[name]; ok {
		return to
	}
	return name
}

// replaces returns the old code of the functions that the patch changes, by
// their old names.
func (r *Result) replaces() Remains {
	out := Remains{}
	for name, fp := range r.old.fp {
		if r.old.wrapper(name) != "" {
			continue // the function with the statement counts
		}
		if new, ok := r.new.fp[r.now(name)]; ok && new == fp {
			continue
		}
		calls := r.old.calls(name, r.old.shares)
		if len(calls) == 0 {
			continue
		}
		owners, lost := r.old.owners(name, r.pairs)
		if lost != "" {
			out.add(name, Code{Held: calls})
			continue
		}
		if outer := r.old.around(name); outer != name {
			owners = append(owners, outer) // it runs what the loop defers
		}
		for _, f := range owners {
			if _, ok := r.new.fp[r.now(f)]; ok {
				out.add(f, Code{Running: calls})
			} else {
				out.add(f, Code{Held: calls})
			}
		}
	}
	return out
}

// remains returns what the old code that is left after the patch calls: that of
// earlier patches, and what this one replaces. The names of the functions in
// signatures stand for others from now on, and nothing calls the old ones any
// more (Result.Leave).
func (r *Result) remains(before Remains, signatures *Replaced) Remains {
	out := Remains{}
	rename := func(calls []string) (now []string) {
		for _, f := range calls {
			// If nothing took over, it stays what it was.
			if to := r.now(f); to != "" && !signatures.has(f) {
				now = append(now, to)
			}
		}
		return now
	}
	for _, p := range []Remains{before, r.replaced} {
		for name, c := range p {
			if signatures.has(name) {
				continue
			}
			c = Code{rename(c.Running), rename(c.Held)}
			_, was := r.old.fp[name]
			_, is := r.new.fp[name]
			switch now := r.now(name); {
			case now != "":
				if !was && is { // it is back, and takes over
					c = Code{Running: joined(c.Running, c.Held)}
				}
				out.add(now, c)
			default:
				out.add(name, Code{Held: joined(c.Running, c.Held)})
			}
		}
	}
	return out
}

// touched adds the functions of the package whose parameters may go to other
// places now: those that changed, and those that call one that did. compiled
// says whether a function is declared in a package that the save compiled.
func (r *Result) touched(all map[string]bool, compiled func(name string) bool) {
	from := map[string]string{} // the old names of closures with another number
	for a, b := range r.Closures {
		from[b] = a
	}
	callers := map[string][]string{}
	var next []string
	for name, fp := range r.new.fp {
		was, moved := from[name]
		if !moved && r.now(name) == name {
			was = name
		}
		// An instance of a generic function can be new here and not in the
		// program, but is the same there if its package is.
		if old, ok := r.old.fp[was]; !ok && compiled(name) || ok && old != fp {
			next = append(next, name)
		}
		for _, f := range r.new.calls(name, nil) {
			callers[f] = append(callers[f], name)
			if all[f] {
				next = append(next, name)
			}
		}
	}
	for len(next) > 0 {
		name := next[len(next)-1]
		next = next[:len(next)-1]
		if !all[name] {
			all[name] = true
			next = append(next, callers[name]...)
		}
	}
}

// Escape is a function that may keep the address of a variable of old code
// that calls it.
type Escape struct {
	Func   string // the one called
	Leak   *Leak  // what it does now and did not do before; nil if that is unknown
	Caller string // whose old code it is, by its name in the running code
	Held   bool   // it can be called at any time, and not only if a goroutine is in it
}

// Escapes returns what can go wrong if the results are patched. rs must have the
// results for packages before those for packages that import them. remains is
// the old code of the program before that.
func Escapes(rs []*Result, remains ...Remains) []Escape {
	touched := map[string]bool{}
	rs = slices.DeleteFunc(slices.Clone(rs), func(r *Result) bool { return r.new == nil })
	compiled := func(name string) bool {
		return slices.ContainsFunc(rs, func(r *Result) bool { return strings.HasPrefix(name, r.prefix+".") })
	}
	old := Remains{}
	for _, r := range rs {
		r.touched(touched, compiled)
		remains = append(remains, r.replaced)
	}
	for _, p := range remains {
		for caller, c := range p {
			old.add(caller, c)
		}
	}
	find := func(f string) (*Leak, bool) {
		for _, r := range rs {
			now := r.now(f)
			if slices.Contains(r.Wrappers, now) {
				return nil, true // it calls another function
			}
			if _, here := r.new.fp[now]; here && touched[now] {
				if leak, ok := r.escapes(f, now, rs); ok {
					return leak, true
				}
			}
		}
		return nil, false
	}
	var out []Escape
	for _, caller := range slices.Sorted(maps.Keys(old)) {
		c := old[caller]
		for i, calls := range [][]string{c.Held, c.Running} {
			for _, f := range calls {
				if leak, ok := find(f); ok {
					out = append(out, Escape{f, leak, caller, i == 0})
				}
			}
		}
	}
	return out
}

// escapes reports whether the function f may keep something now that it did not
// keep before, and what, if that is known. rs are the results of the save.
func (r *Result) escapes(f, now string, rs []*Result) (*Leak, bool) {
	if _, closure := r.old.tree.parent[f]; closure {
		// The compiler does not say what becomes of what it captures.
		funcs := r.oldLeaks().Funcs
		_, called := funcs[position(r.old.syms[f])]
		return nil, called || funcs == nil || r.old.shares(f)
	}
	prefix, name := cutPackage(now)
	old := r.oldLeaks().Funcs[name]
	leaks, known := r.newLeaks().Funcs[name]
	if strings.Contains(name, "[") {
		if strings.HasSuffix(name, "-fm") {
			return nil, false // it only calls the method, which counts itself
		}
		old, leaks, known = r.instance(now, rs)
	} else if prefix != r.prefix {
		known = false
	}
	if !known {
		return nil, true
	}
	l := weaker(old, leaks)
	if l != nil && (l.To == "" || l.Maybe) {
		return nil, true
	}
	return l, l != nil
}

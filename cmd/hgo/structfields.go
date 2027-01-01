package main

import (
	"cmp"
	"flag"
	"go/types"
	"maps"
	"os/exec"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// This file is for -struct-fields, which is on by default: a struct type whose
// fields changed is patched if the program has no value with the old ones. hgo
// looks at what the code tells, and agent/layouts.go at the rest.

func (f *buildFlags) structFieldsFlag(fs *flag.FlagSet) {
	fs.BoolVar(&f.structs, "struct-fields", true, "patch changed struct fields and tags without a restart, if the program has no value of the old type in use; the program needs more memory for it")
}

// past returns what a session of the program notes for this, nil without it.
func (f *buildFlags) past() *pastCode {
	if !f.structs {
		return nil
	}
	return &pastCode{funcs: map[string]bool{}, constants: map[string]bool{}, raw: map[string]bool{}, refs: map[string]map[string]bool{}, methods: map[string]bool{}}
}

// forStructFields tells the agent to note the types of values.
func forStructFields(cmd *exec.Cmd) { cmd.Env = append(cmd.Env, proto.LayoutEnv+"=1") }

// pastCode is what a package has of code before the running one. A goroutine
// can still be in it, with values that the running code doesn't have.
type pastCode struct {
	funcs map[string]bool // that were patched, or are gone, by the names of the running code
	// kept is a function with closures that keep their old code and are not on
	// the heap, where the agent finds the others; "" if none.
	kept string
	// constants are the type symbols of which it may have put a constant value
	// into an interface.
	constants map[string]bool
	// raw are the names in files that used unsafe.Pointer, see diff.RawNames.
	raw map[string]bool
	// refs is what the types of earlier sources mention, see diff.AddTypeNames.
	refs map[string]map[string]bool
	// methods are the types that may have had methods, see diff.MethodNames.
	methods map[string]bool
}

// replaced records that sources are no longer those of the running code.
func (p *pastCode) replaced(sources map[string][]byte) {
	if p == nil {
		return
	}
	for _, name := range diff.RawNames(sources) {
		p.raw[name] = true
	}
	diff.AddTypeNames(p.refs, sources)
	for _, name := range diff.MethodNames(sources) {
		p.methods[name] = true
	}
}

// rawTypes returns p.raw with all that types of those names stand for or have in
// them, in any package and at any time: type Alias = lib.T.
func (p *pastCode) rawTypes(sessions map[string]*session) map[string]bool {
	if len(p.raw) == 0 {
		return nil
	}
	refs := map[string]map[string]bool{}
	for _, s := range sessions {
		diff.AddTypeNames(refs, s.sources)
	}
	out := map[string]bool{}
	var add func(name string)
	add = func(name string) {
		if out[name] {
			return
		}
		out[name] = true
		for n := range refs[name] {
			add(n)
		}
		for _, s := range sessions {
			if s.structs != nil {
				for n := range s.structs.refs[name] {
					add(n)
				}
			}
		}
	}
	for name := range p.raw {
		add(name)
	}
	return out
}

// add records that the code d compares with the one before it now runs.
func (p *pastCode) add(d *diff.Result) {
	if p == nil {
		return
	}
	p.kept = cmp.Or(p.kept, strings.Join(slices.Sorted(slices.Values(d.KeptFixed))[:min(1, len(d.KeptFixed))], ""))
	for _, t := range d.Constants {
		p.constants[t] = true
	}
	was := p.funcs
	p.funcs = map[string]bool{}
	for _, name := range append(slices.Collect(maps.Keys(was)), d.Outdated...) {
		if now, moved := d.Closures[name]; moved {
			name = now
		}
		if name != "" {
			p.funcs[name] = true
		}
	}
}

// relayout finds the types that change with the packages in all, for check.
// generics are the generic ones whose declaration changed.
func (r *runner) relayout(all []*compiled, generics []string) error {
	if !r.flags.structs {
		return nil
	}
	var pkgs []diff.Compared
	for _, c := range all {
		if !c.s.added {
			pkgs = append(pkgs, diff.Compared{Old: c.s.base, New: c.res.Object, PkgPath: c.res.PkgPath})
		}
	}
	types, err := diff.Relayouts(pkgs, generics)
	if err != nil {
		return err
	}
	if len(types.Refused) > 0 {
		return needsRestart("type changed: " + names(types.Refused))
	}
	for _, c := range all {
		c.relayout = types
	}
	return nil
}

// structFields returns what the agent has to do for the types that change with
// edits, nil if there are none. It adds to left, which is as in proto.Request.
// The error is a restartError if a value of the old type may be out of reach.
func structFields(edits []edit, left map[string]string, sessions map[string]*session) (*proto.Layouts, error) {
	if len(edits) == 0 || edits[0].c.relayout == nil || len(edits[0].c.relayout.Types)+len(edits[0].c.relayout.Generics) == 0 {
		return nil, nil
	}
	types := edits[0].c.relayout
	out := &proto.Layouts{Name: changedType(edits), Shapes: types.Shapes, Generics: types.Generics}
	for _, l := range types.Types {
		if l.Relaid {
			out.Relaid = append(out.Relaid, l.Name)
		} else {
			out.Tags = append(out.Tags, l.Name)
		}
	}
	for _, l := range types.Fit {
		out.Fit = append(out.Fit, l.Name)
	}
	if len(types.Relaid()) == 0 {
		return out, nil
	}

	changed := map[string]bool{}
	for name := range types.Relaid() {
		changed[strings.TrimPrefix(name, "type:")] = true
	}
	var why []string
	what := "type changed: " + out.Name
	restart := func(reason string) { why = append(why, what+", and "+reason) }
	old := map[string]bool{}
	var results []*diff.Result
	for _, e := range edits {
		s, d := e.c.s, e.d
		if s.added {
			continue
		}
		results = append(results, d)
		pkg := shortName(e.c.res.PkgPath)
		if s.sources == nil {
			restart("hgo doesn't know the source of the running " + pkg)
			continue
		}
		if e.c.res.Asm != "" || e.c.res.C != "" {
			restart(pkg + " has assembly or C code")
		}
		archives := maps.Clone(s.archives)
		if archives == nil {
			archives = map[string]string{}
		}
		for _, s := range sessions {
			if !s.cgo && !s.added && s.importPath != "" {
				archives[s.importPath] = s.base
			}
		}
		uses, err := diff.StructsIn(s.sources, e.c.res.PkgPath, archives, changed)
		if err != nil {
			details("%s: %v", pkg, err)
			restart("hgo can't tell what " + pkg + " does with it")
			continue
		}
		for _, h := range uses.Hidden {
			restart(h)
		}
		for _, name := range uses.Nameless {
			base := name[strings.LastIndex(name, ".")+1:]
			for _, s := range sessions {
				if s.structs != nil && s.structs.methods[base] {
					restart("the values are too small to find: " + shortName(name))
					break
				}
			}
		}
		if len(uses.Vars) > 0 {
			var vars []string
			for _, v := range uses.Vars {
				vars = append(vars, e.c.res.PkgPath+"."+v)
			}
			restart("a package-level variable has one: " + names(vars))
		}
		if _, other := d.Resizes(uses, changed); len(other) > 0 {
			why = append(why, "signature changed: "+names(other))
		}
		if len(d.Boxed) > 0 {
			restart("a constant one is in an interface: " + names(d.Boxed))
		}
		for name := range changed {
			if s.structs.constants["type:"+name] {
				restart("an earlier version of " + pkg + " may have put a constant one into an interface")
				break
			}
		}
		raw := s.structs.rawTypes(sessions)
		for name := range changed {
			if raw[name[strings.LastIndex(name, ".")+1:]] {
				restart("an earlier version of " + pkg + " may have made one with unsafe, outside the heap")
				break
			}
		}
		var vars []string
		for name, old := range s.gone {
			if old.Kind == "var" && mayHoldStruct(old.Layout) {
				vars = append(vars, name)
			}
		}
		if len(vars) > 0 {
			restart("a variable that is gone may have had one: " + names(sortedOnce(vars)))
		}
		if len(d.FuncValues) > 0 {
			restart("a function that is gone may still be called: " + names(d.FuncValues))
		}
		kept := d.KeptFixed
		if s.structs.kept != "" {
			kept = append(slices.Clone(kept), s.structs.kept)
		}
		if len(kept) > 0 {
			restart("closures keep their old code: " + names(sortedOnce(kept)))
		}
		for _, f := range slices.Concat(d.Outdated, d.Using(uses), slices.Collect(maps.Keys(s.structs.funcs))) {
			old[f] = true
		}
	}
	if old["main.main"] { // which never returns
		restart("main.main uses it")
	}
	if len(why) > 0 {
		return nil, needsRestart(sortedOnce(why)...)
	}
	for f := range old {
		if left[f] == "" {
			left[f] = what + ", and " + shortName(f) + ", which uses it, is still running"
		}
	}
	out.Early = diff.StartsWith(results, old)
	return out, nil
}

// mayHoldStruct reports whether a variable with that layout, as in diff.Decl,
// can have a struct in it or point to one. Only basic types are sure not to.
func mayHoldStruct(layout string) bool {
	typ, _, _ := strings.Cut(strings.TrimPrefix(layout, "type:"), " ")
	return types.Universe.Lookup(typ) == nil || typ == "any" || typ == "error"
}

// changedType names the type that the source changed, of those that are relaid
// with it.
func changedType(edits []edit) string {
	all := edits[0].c.relayout
	types := slices.Clone(all.Generics)
	for _, e := range edits {
		types = append(types, slices.DeleteFunc(e.d.Declared(), all.Instance)...)
	}
	if len(types) == 0 {
		return strings.TrimPrefix(all.Types[0].Name, "type:")
	}
	return names(sortedOnce(types))
}

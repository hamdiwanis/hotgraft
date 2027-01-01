package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// signatures patches functions whose signature changed, for hgo run:
// internal/diff/replace.go says when that is right. It keeps what is needed for
// that about the code the program ran before. hgo patch does not know all of
// the program and of what it ran, so there a changed signature is refused.
type signatures struct {
	past diff.Past
	// methods are the types with a method whose signature changed, if the
	// process had a descriptor of the type then: that one keeps the method as
	// it was.
	methods map[string]typeMethods
	// next is methods once the save that check looked at is patched.
	next map[string]typeMethods
	// old is what earlier versions of the code can find methods by.
	old dynamicCode
}

type typeMethods struct {
	replaced map[string]bool
	types    map[string]map[string]bool // that each of its methods has had, by name
}

func (t typeMethods) clone() typeMethods {
	c := typeMethods{map[string]bool{}, map[string]map[string]bool{}}
	maps.Copy(c.replaced, t.replaced)
	for name, types := range t.types {
		c.types[name] = maps.Clone(types)
	}
	return c
}

func (t typeMethods) add(sets ...diff.Methods) {
	for _, m := range sets {
		for name, typ := range m {
			t.addTypes(map[string]map[string]bool{name: {typ: true}})
		}
	}
}

func (t typeMethods) addTypes(all map[string]map[string]bool) {
	for name, types := range all {
		if t.types[name] == nil {
			t.types[name] = map[string]bool{}
		}
		maps.Copy(t.types[name], types)
	}
}

// replace finds out what the packages in all, those a save compiled, replace.
// It sets c.replaced.
func (s *signatures) replace(sessions map[string]*session, all []*compiled) (*diff.Replaced, error) {
	var pkgs []diff.Package
	done := map[*session]bool{}
	for _, c := range all {
		done[c.s] = true
		if !c.s.added {
			pkgs = append(pkgs, diff.Package{Path: c.res.PkgPath, Old: c.s.base, New: c.res.Object, OldSigs: c.s.sigs, NewSigs: c.sigs, Gone: c.s.gone})
		}
	}
	for _, x := range sessions {
		if !done[x] && !x.cgo && !x.added {
			pkgs = append(pkgs, diff.Package{Path: x.pkgPath, Old: x.base})
		}
	}
	r, err := diff.Replace(pkgs, &s.past)
	for _, c := range all {
		c.replaced = r
	}
	return r, err
}

// check returns a restartError if something but the calls that diff.Replace
// knows can get to the old version of a function that r replaces or an earlier
// save did: an interface, a lookup by name, or go:linkname in a package that
// was not compiled. sets are the method sets that changed since the program
// started.
func (s *signatures) check(r *diff.Replaced, sets *methodSets, k known, edits []edit) error {
	for _, e := range edits {
		if e.c.s.added {
			continue
		}
		// The program may go on in that code.
		d, err := diff.ReadDynamic(e.c.s.base)
		if err != nil {
			return err
		}
		s.old.add(d)
	}
	s.next = maps.Clone(s.methods)
	if len(r.Funcs) == 0 && len(s.next) == 0 {
		return nil
	}
	// A type that the process does not have comes with the patch, as it is now.
	var symbols []string
	for typ := range r.Methods {
		symbols = append(symbols, "type:"+typ)
	}
	found := map[string][]string{}
	if len(symbols) > 0 {
		var err error
		if found, err = k.find(symbols); err != nil {
			return err
		}
	}
	for symbol := range found {
		typ := strings.TrimPrefix(symbol, "type:")
		m := r.Methods[typ]
		t := s.next[typ].clone()
		maps.Copy(t.replaced, m.Names)
		t.add(m.Sets.Old, m.Sets.New)
		if s.next == nil {
			s.next = map[string]typeMethods{}
		}
		s.next[typ] = t
	}
	code, err := sets.read(k)
	if err != nil {
		return err
	}
	code.add(&diff.Dynamic{Interfaces: s.old.interfaces, ByName: s.old.byName, Named: s.old.named})
	var why []string
	for _, f := range slices.Sorted(maps.Keys(r.Funcs)) {
		for _, pkg := range code.refers[f] {
			// Those the save compiled were looked at more closely.
			if !slices.ContainsFunc(edits, func(e edit) bool { return e.c.res.ImportPath == pkg }) {
				why = append(why, signatureChanged(f, "which "+pkg+" refers to (go:linkname)"))
				break
			}
		}
	}
	reached := map[string]string{} // by type
	for typ := range s.next {
		m := s.next[typ].clone()
		m.addTypes(sets.types[typ].Had)
		if f, w := code.reaches(typ, m); w != "" {
			reached[typ] = signatureChanged(f, w)
		} else if names := sets.asked(typ, m.replaced); code.templates && len(names) > 0 {
			reached[typ] = signatureChanged(diff.MethodSymbol(typ, names[0]), "and "+build.SymbolPackage(evalField)+" looks up methods by name")
		}
	}
	why = append(why, perType(reached)...)
	if len(why) > 0 {
		return needsRestart(why...)
	}
	return nil
}

// patched records that the save is live that replace and check looked at.
func (s *signatures) patched(r *diff.Replaced, edits []edit) {
	s.methods = s.next
	var changes []*diff.Result
	for _, e := range edits {
		changes = append(changes, e.d)
	}
	s.past.Add(r, changes...)
}

// add adds what is new in d.
func (c *dynamicCode) add(d *diff.Dynamic) {
	if c.interfaces == nil {
		c.interfaces = map[string]diff.Methods{}
	}
	maps.Copy(c.interfaces, d.Interfaces)
	c.byName, c.named = sortedOnce(append(c.byName, d.ByName...)), sortedOnce(append(c.named, d.Named...))
}

// reaches tells by what code can call a replaced method of the type typ without
// naming it, and which one.
func (c *dynamicCode) reaches(typ string, m typeMethods) (method, why string) {
	for _, name := range slices.Sorted(maps.Keys(m.replaced)) {
		symbol := diff.MethodSymbol(typ, name)
		var has []string
		for iface, methods := range c.interfaces {
			if _, ok := methods[name]; !ok {
				continue
			}
			// Whatever versions of the methods the process has for the type
			// and new code for the interface: if some go together, that may
			// be what happens.
			ok := true
			for n, t := range methods {
				ok = ok && m.types[n][t]
			}
			if ok {
				has = append(has, iface)
			}
		}
		if len(has) > 0 {
			return symbol, "which is a method of " + interfaces(has)
		}
		if w := c.lookedUp("", diff.Methods{name: ""}); w != "" {
			return symbol, strings.TrimPrefix(w, " "+name+", ")
		}
	}
	return "", ""
}

// declares reports whether the symbol f is one of the package.
func (c *compiled) declares(f string) bool {
	return strings.HasPrefix(f, diff.SymbolPrefix(c.res.PkgPath)+".")
}

// replace adds to req, which patches the edits, what the save replaces.
func replace(edits []edit, req *proto.Request) {
	r := edits[0].c.replaced
	if r == nil || len(r.Funcs) == 0 || len(req.Packages) == 0 {
		return
	}
	// All of it is one patch, so it does not matter which package has it.
	closures := maps.Clone(req.Packages[0].Closures)
	if closures == nil {
		closures = map[string]string{}
	}
	for f := range r.Funcs {
		closures[f] = ""
	}
	req.Packages[0].Closures = closures
	req.Leave = maps.Clone(r.Leave)
	if req.Leave == nil {
		req.Leave = map[string]string{}
	}
	for _, e := range edits {
		maps.Copy(req.Leave, e.d.Leave)
	}
	// A template that is about to call the old version has found it already.
	for typ, m := range r.Methods {
		for name := range m.Names {
			if _, ok := req.Methods[typ]; ok && diff.Exported(name) {
				req.Leave[evalField] = diff.MethodSymbol(typ, name)
			}
		}
	}
}

// signatureChanged is a reason to restart.
func signatureChanged(f, why string) string {
	return "signature changed: " + shortName(f) + ", " + why
}

// refusals returns the reasons for what diff refused to replace, one for each
// function.
func refusals(list []diff.Refusal) []string {
	var why []string
	told := map[string]bool{}
	for _, r := range list {
		if told[r.Func] {
			continue
		}
		told[r.Func] = true
		by := make([]any, len(r.By))
		for i, s := range r.By {
			by[i] = function(s)
		}
		why = append(why, signatureChanged(r.Func, fmt.Sprintf(r.Why, by...)))
	}
	return why
}

// stillRunning is the reason if a function that calls a replaced one does not
// return.
func stillRunning(req proto.Request, resp *proto.Response) string {
	return signatureChanged(req.Leave[resp.Running], "called by "+function(resp.Running)+", which is still running")
}

var statement = regexp.MustCompile(`(\.(gowrap|deferwrap)\d+)+$`)

// function is shortName for a symbol that can also be what the compiler makes
// for a go or defer statement, or a type: that one is named as its function.
func function(sym string) string {
	sym = statement.ReplaceAllString(sym, "")
	if build.SymbolPackage(sym) == "" || strings.ContainsAny(sym, "{ ") {
		return sym
	}
	return shortName(sym)
}

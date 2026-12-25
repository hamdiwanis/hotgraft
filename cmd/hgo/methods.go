package main

import (
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// methodSets knows the types whose method set changed since the program
// started. The process keeps the type descriptors it has, so it does not find
// the new methods where it looks for them at run time (x.(fmt.Stringer), {{.Total}}
// in a template), and still finds the old. That goes unnoticed unless the new
// methods make the type implement an interface, the old ones did, or something
// looks them up by name. Then the program has to restart, maybe only at a
// later save that brings the interface.
type methodSets struct {
	types   map[string]methodSet     // by the type's name ("*main.T")
	dynamic map[string]*diff.Dynamic // by file, of archives in the build cache
}

// methodSet is the method set of a type.
type methodSet struct {
	Now diff.Methods // in the newest code
	// Had has the types of all the methods that it has had, by name. A method
	// can have several, also because it was gone in between.
	Had   map[string]map[string]bool
	Moved map[string]bool // those that became another function (diff.MethodSets)
}

// with returns the method sets with those that edits change. m stays as it is.
func (m methodSets) with(edits []edit) methodSets {
	m.types = maps.Clone(m.types)
	for _, e := range edits {
		m.add(e.d.Methods)
	}
	return m
}

// add records the method sets that a save changes.
func (m *methodSets) add(changes map[string]diff.MethodSets) {
	for typ, c := range changes {
		s := methodSet{Now: c.New, Had: map[string]map[string]bool{}, Moved: map[string]bool{}}
		maps.Copy(s.Moved, m.types[typ].Moved)
		for _, name := range c.Moved {
			s.Moved[name] = true
		}
		had := typeMethods{types: s.Had}
		had.addTypes(m.types[typ].Had)
		had.add(c.Old, c.New)
		if m.types == nil {
			m.types = map[string]methodSet{}
		}
		m.types[typ] = s
	}
}

// known is a running program and the code it consists of, for
// methodSets.check.
type known struct {
	pid        int
	instance   string            // as in session
	archives   map[string]string // packages that don't change, by import path
	own        map[string]string // the program's own, as they are now
	linked     func(pkg string) bool
	all        bool             // these are all packages of the program
	interrupts <-chan os.Signal // as in session
}

// find asks the process which of the symbols it has.
func (k known) find(symbols []string) (map[string][]string, error) {
	resp, err := send(k.pid, proto.Request{Find: symbols, Instance: k.instance}, k.interrupts)
	switch {
	case err != nil:
		return nil, err
	case resp.NeedsRestart:
		return nil, needsRestart(resp.Error)
	case !resp.OK:
		return nil, &agentError{resp.Error}
	}
	return resp.Found, nil
}

// check returns a restartError if the program would do something differently
// with the method sets of the newest code.
func (m *methodSets) check(k known) error {
	if len(m.types) == 0 {
		return nil
	}
	var symbols []string
	for typ := range m.types {
		symbols = append(symbols, "type:"+typ)
	}
	found, err := k.find(symbols)
	if err != nil {
		return err
	}
	m.came(found)
	code := sync.OnceValues(func() (*dynamicCode, error) { return m.read(k) })
	why := map[string]string{} // by type
	for symbol, has := range found {
		typ := strings.TrimPrefix(symbol, "type:")
		w, err := m.types[typ].stale(typ, has, code)
		if err != nil {
			return err
		}
		if w != "" {
			why[typ] = w
		}
	}
	if len(why) > 0 {
		return needsRestart(perType(why)...)
	}
	return nil
}

// came forgets what the types were like that are not in found: the process does
// not have them, and they come with a patch, as they are then.
func (m *methodSets) came(found map[string][]string) {
	for typ, s := range maps.Clone(m.types) {
		if _, ok := found["type:"+typ]; !ok {
			delete(m.types, typ)
			m.add(map[string]diff.MethodSets{typ: {New: s.Now}})
		}
	}
}

// stale tells why the descriptor that the process has for the type does not do
// with the newest code, if so. has are the methods in it.
func (s methodSet) stale(typ string, has []string, read func() (*dynamicCode, error)) (string, error) {
	was, gained, lost := diff.Methods{}, diff.Methods{}, diff.Methods{}
	moved, retyped := map[string]bool{}, map[string]bool{}
	for _, name := range has {
		now, ok := s.Now[name]
		if was[name] = now; len(s.Had[name]) > 1 {
			retyped[name] = true // it can be any of the types
		} else {
			for t := range s.Had[name] {
				was[name] = t
			}
		}
		if !ok {
			lost[name] = was[name]
		} else if s.Moved[name] {
			moved[name] = true
		}
	}
	for name, t := range s.Now {
		if _, ok := was[name]; !ok {
			gained[name] = t
		}
	}
	if len(gained)+len(lost)+len(moved)+len(retyped) == 0 {
		return "", nil
	}
	code, err := read()
	if err != nil {
		return "", err
	}
	w := code.implements(was, s.Now)
	if w == "" {
		w = code.lookedUp("has a new method", gained)
	}
	if w == "" {
		w = code.lookedUp("lost the method", lost)
	}
	if w != "" {
		return "method set changed: " + shortType(typ) + " " + w, nil
	}
	if f, w := code.reaches(typ, typeMethods{moved, s.Had}); w != "" {
		return "promoted method changed: " + shortName(f) + ", " + w, nil
	}
	if f, w := code.reaches(typ, typeMethods{retyped, s.Had}); w != "" {
		return signatureChanged(f, w), nil
	}
	return "", nil
}

// noPointer makes *main.T and main.(*T).F the same as main.T and main.T.F.
var noPointer = strings.NewReplacer("(*", "", ")", "", "*", "")

// perType sorts reasons that are by type. A pointer type also has the methods of
// the type it points to: what is the matter with both is told once.
func perType(why map[string]string) (all []string) {
	for _, typ := range slices.Sorted(maps.Keys(why)) {
		elem, pointer := strings.CutPrefix(typ, "*")
		if !pointer || noPointer.Replace(why[typ]) != noPointer.Replace(why[elem]) {
			all = append(all, why[typ])
		}
	}
	return all
}

// dynamicCode is what the program can find methods by at run time.
type dynamicCode struct {
	interfaces map[string]diff.Methods
	byName     []string            // functions that look up methods by any name
	named      []string            // the methods looked up by a fixed name
	refers     map[string][]string // what packages name without importing it, with these
	all        bool                // as in known
}

// implements tells which interfaces a type implements that has the methods
// now, and one that had them as they were did not, or the other way round.
func (c *dynamicCode) implements(was, now diff.Methods) string {
	var more, less []string
	for name, iface := range c.interfaces {
		switch before, after := was.Implements(iface), now.Implements(iface); {
		case after && !before:
			more = append(more, name)
		case before && !after:
			less = append(less, name)
		}
	}
	switch {
	case len(more) > 0:
		return "now implements " + interfaces(more)
	case len(less) > 0:
		return "no longer implements " + interfaces(less)
	}
	return ""
}

// lookedUp tells which of the methods code can look for by name; what says
// what happened to them.
func (c *dynamicCode) lookedUp(what string, methods diff.Methods) string {
	for _, name := range slices.Sorted(maps.Keys(methods)) {
		switch {
		case !diff.Exported(name):
		case len(c.byName) > 0:
			return fmt.Sprintf("%s %s, and %s looks up methods by name", what, name, build.SymbolPackage(c.byName[0]))
		case slices.Contains(c.named, name):
			return fmt.Sprintf("%s %s, and code looks it up by name", what, name)
		case !c.all:
			return fmt.Sprintf("%s %s, and hgo patch can't tell who may look for it", what, name)
		}
	}
	return ""
}

// interfaces lists at most three interfaces, those with the best names first.
func interfaces(all []string) string {
	rank := func(name string) int {
		pkg, typ, _ := strings.Cut(name[strings.LastIndexByte(name, '/')+1:], ".")
		switch {
		case strings.HasPrefix(name, "interface {"):
			return 2
		case typ == "" || typ[0] < 'A' || typ[0] > 'Z' || strings.Contains("/"+name, "/internal/") || pkg == "internal":
			return 1
		}
		return 0
	}
	slices.SortFunc(all, func(a, b string) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	if r := rank(all[0]); r < 2 {
		all = slices.DeleteFunc(all, func(name string) bool { return rank(name) > r })
	}
	if len(all) > 3 {
		all = append(all[:3:3], fmt.Sprintf("%d more", len(all)-3))
	}
	for i, name := range all {
		all[i] = shortType(name)
	}
	return strings.Join(all, ", ")
}

// shortType is shortName for a type: *example.com/app/store.T -> *store.T.
func shortType(name string) string {
	if strings.ContainsAny(name, "{ ") {
		return name
	}
	t, pointer := strings.CutPrefix(name, "*")
	if pointer {
		return "*" + shortName(t)
	}
	return shortName(t)
}

// read finds out how the program can come by methods at run time.
func (m *methodSets) read(k known) (*dynamicCode, error) {
	type file struct {
		pkg, path string
		own       bool
		d         *diff.Dynamic
		err       error
	}
	var files []*file
	for pkg, path := range k.own {
		files = append(files, &file{pkg: pkg, path: path, own: true})
	}
	for pkg, path := range k.archives {
		if _, own := k.own[pkg]; !own {
			files = append(files, &file{pkg: pkg, path: path, d: m.dynamic[path]})
		}
	}
	var wg sync.WaitGroup
	busy := make(chan bool, min(runtime.GOMAXPROCS(0), 4))
	for _, f := range files {
		if f.d != nil {
			continue
		}
		wg.Add(1)
		busy <- true
		go func() {
			defer func() { <-busy; wg.Done() }()
			f.d, f.err = diff.ReadDynamic(f.path)
		}()
	}
	wg.Wait()
	if m.dynamic == nil {
		m.dynamic = map[string]*diff.Dynamic{}
	}
	c := &dynamicCode{interfaces: map[string]diff.Methods{}, refers: map[string][]string{}, all: k.all}
	var linked []string
	for _, f := range files {
		if f.err != nil {
			return nil, f.err
		}
		if !f.own {
			m.dynamic[f.path] = f.d // its path has a hash of the contents
		}
		maps.Copy(c.interfaces, f.d.Interfaces)
		c.named = append(c.named, f.d.Named...)
		for _, name := range f.d.Refers {
			c.refers[name] = append(c.refers[name], f.pkg)
		}
		if f.own || !k.linked(f.pkg) {
			c.byName = append(c.byName, f.d.ByName...)
		} else if f.pkg != "reflect" && !strings.HasPrefix(f.pkg, loaderPkg) {
			linked = append(linked, f.d.ByName...)
		}
	}
	if len(c.byName) == 0 && len(linked) > 0 {
		// A package can be there without the function: the linker leaves out
		// what nothing calls.
		found, err := k.find(linked)
		if err != nil {
			return nil, err
		}
		c.byName = slices.Collect(maps.Keys(found))
	}
	slices.Sort(c.byName)
	return c, nil
}

// loaderPkg starts the paths of the packages that load patches. They look at
// the methods of types too, but call none.
const loaderPkg = hotgraftModule + "/internal/goloader"

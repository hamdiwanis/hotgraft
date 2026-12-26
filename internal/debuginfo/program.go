// Package debuginfo tells a debugger about the code that patches load into a
// running program on Linux.
//
// A debugger reads the debug information of the program's file, and that of
// each file in the dynamic linker's list of loaded files. hgo writes files
// that have nothing but debug information, and the agent has a list of its own
// with them in the program's memory (see agent/debuginfo_linux.go). What is in
// them is what the compiler wrote into the objects of the patches, linked for
// the addresses where the loader put the code.
package debuginfo

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// Program follows where the functions of a running program are.
type Program struct {
	// Archive returns the compiled package with an import path, or "".
	Archive func(pkg string) string

	x     *Exe
	funcs []uint64 // where the functions in the program's file start, sorted
	dir   string   // for the files
	base  string   // the file with the linker's debug information of the own packages
	list  uint64   // address of the agent's variable, as in the program's file
	slide uint64   // what is added to the addresses in the program's file
	files int      // written so far

	objects map[string]string // the newest object of each package, by symbol prefix
	own     map[string]bool   // packages whose debug information is in base
	changed map[string]bool   // those that are not as they were built
	places  map[uint64]*place // the functions of own packages, and loaded ones, by address
	modules []*module
	globals map[string]uint64 // variables that patches loaded

	shown map[string]bool // files on the agent's list
	delta bool            // the list has files that were added for a debugger
	vars  map[string]bool // of globals, those the files on the list have

	consts map[string]string // the constants of own packages as the files on the list have them
	told   map[string]string // those that View.Constants had since
}

// module is what a patch loaded.
type module struct {
	text        uint64
	types       *moduleTypes // nil if it has none
	descriptors map[string]*symbol
}

// place is where a function is. A function can be in several places: patches
// load closures again, for one.
type place struct {
	at, size uint64
	was      string  // its name when it was compiled
	name     string  // in the newest code; "" if nothing there takes over from it
	pkg      string  // the package whose object it is from
	code     string  // function.id; "" if unknown
	target   uint64  // where the jump at its start goes, or 0
	mod      *module // nil in the program itself
	pcsp     []byte  // as in function, for loaded ones
	topFrame bool

	// What the files on the list say about it.
	says  string // see Program.describe
	first uint64 // the lowest address where a description starts
	locs  locations
}

// locations is where the location lists of a function are that a debugger
// uses: those in the first file with a unit that covers the function's
// addresses, whichever file has the variable.
type locations struct {
	known bool
	at    uint32 // offset in that file
	id    string // hash of the lists
}

// New prepares the program at exe, which is not running yet: the debug
// information of the packages own, given by symbol prefix, moves from it to
// the new file base in the folder dir. The agent's variable list tells a
// debugger where that is, once the program runs.
func New(exe, dir, base string, own []string, list string) (*Program, error) {
	x, err := OpenExe(exe)
	if err != nil {
		return nil, err
	}
	defer x.Close()
	p := &Program{x: x, dir: dir, base: base, objects: map[string]string{}, own: map[string]bool{}, changed: map[string]bool{},
		Archive: func(string) string { return "" }, places: map[uint64]*place{}, globals: map[string]uint64{}, vars: map[string]bool{}, shown: map[string]bool{base: true},
		consts: map[string]string{}, told: map[string]string{}}
	for _, pkg := range own {
		p.own[pkg] = true
	}
	p.funcs = slices.Sorted(maps.Keys(x.funcAt))
	for _, u := range x.units {
		if !p.own[u.pkg] {
			continue
		}
		for _, f := range u.funcs {
			size := x.syms[x.funcAt[f.addr]].Size
			name := x.funcAt[f.addr]
			p.places[f.addr] = &place{at: f.addr, size: size, was: name, name: name, pkg: u.pkg, first: f.addr, says: "?", locs: locations{at: f.locs}}
		}
	}
	p.list = x.syms[list].Value
	if err := x.Split(base, p.own, list); err != nil {
		return nil, err
	}
	// Only types are needed from here on.
	maps.DeleteFunc(x.secs, func(name string, _ []byte) bool { return name != "debug_info" })
	return p, nil
}

// Started tells which objects the program's own packages are, files by symbol
// prefix, and where the program's file is now. A function whose code is not that of its object stays unknown once
// its package changes.
func (p *Program) Started(program string, objects map[string]string) error {
	exe, err := os.Open(program)
	if err != nil {
		return err
	}
	defer exe.Close()
	r := p.reader()
	maps.Copy(p.objects, objects)
	for pkg := range objects {
		if o, err := r.object(pkg); err != nil {
			return err
		} else if err := p.constants(o, p.consts); err != nil {
			return err
		}
	}
	for _, at := range slices.Sorted(maps.Keys(p.places)) {
		pl := p.places[at]
		o, err := r.object(pl.pkg)
		if err != nil {
			return err
		}
		if o == nil {
			continue // uses cgo in a way that is never patched (build.CgoError)
		}
		f := o.funcs[pl.was]
		if f == nil || uint64(len(f.data)) != pl.size {
			continue
		}
		code, err := p.x.code(exe, pl.at, len(f.data))
		if err != nil {
			return err
		}
		if sameCode(f, code) {
			pl.code, pl.says = f.id(), f.lineID()
			pl.locs.id, pl.locs.known = f.locID(), true
		}
	}
	return nil
}

// Patched takes note of a patch: req, if resp.OK, and what the agent loaded
// for it. The files in req are only read, and may go away or change later,
// except for the archives of packages that are not own ones.
func (p *Program) Patched(req proto.Request, resp *proto.Response) error {
	pkgs := req.All()
	closures := map[string]string{} // as the agent does it: the first counts
	for _, pkg := range pkgs {
		for old, name := range pkg.Closures {
			if _, again := closures[old]; !again {
				closures[old] = name
			}
		}
	}
	if resp.OK && len(closures) > 0 {
		for _, pl := range p.places {
			if name, ok := closures[pl.name]; ok {
				pl.name = name
			}
		}
	}
	l := resp.Loaded
	if l == nil {
		return nil
	}
	p.slide = l.List - p.list
	r := p.reader()
	var objects []*Object // those of the patched packages first
	have := map[string]bool{}
	read := func(file, pkg string) error {
		if have[pkg] {
			return nil
		}
		have[pkg] = true
		o, err := r.read(file, pkg)
		objects = append(objects, o)
		return err
	}
	for _, pkg := range pkgs {
		if err := read(pkg.Object, pkg.PkgPath); err != nil {
			return err
		}
	}
	for _, a := range req.Archives {
		if resp.OK && p.objects[a.PkgPath] == "" {
			p.objects[a.PkgPath] = a.Path
		}
		if err := read(a.Path, a.PkgPath); err != nil {
			return err
		}
	}

	m := &module{text: l.Text - p.slide}
	p.modules = append(p.modules, m)
	for name, addr := range l.Globals {
		p.globals[name] = addr - p.slide
	}
	if len(l.TypeAddrs) > 0 {
		m.types = &moduleTypes{base: l.Types - p.slide, at: map[string]uint64{}}
		m.descriptors = map[string]*symbol{}
		for name, addr := range l.TypeAddrs {
			if name, ok := strings.CutPrefix(name, "type:"); ok {
				m.types.at[name] = addr - p.slide
				m.keep("type:"+name, objects)
			}
		}
	}
	for name, addr := range l.Funcs {
		addr -= p.slide
		for _, o := range objects {
			if f := o.funcs[name]; f != nil {
				p.places[addr] = &place{at: addr, size: uint64(len(f.data)), was: name, name: name, pkg: o.pkg, code: f.id(), mod: m,
					pcsp: slices.Clone(f.pcsp), topFrame: f.topFrame, first: addr + 1}
				break
			}
		}
	}
	for _, j := range l.Jumps {
		from, to := j[0]-p.slide, j[1]-p.slide
		pl := p.places[from]
		if pl == nil {
			// Of a package that hgo doesn't patch, with an instance of a
			// generic function that it has in common with one.
			name := p.x.funcAt[from]
			if name == "" {
				continue // without debug information, as assembly
			}
			pl = &place{at: from, size: p.x.syms[name].Size, was: name, first: from}
			p.places[from] = pl
		}
		pl.target = to
	}
	return nil
}

// keep copies the descriptor of a type and of those it consists of.
func (m *module) keep(name string, objects []*Object) {
	if m.descriptors[name] != nil {
		return
	}
	for _, o := range objects {
		s := o.types[name]
		if s == nil {
			continue
		}
		c := &symbol{name: s.name, data: slices.Clone(s.data), relocs: slices.Clone(s.relocs)}
		m.descriptors[name] = c
		for i, r := range c.relocs {
			if r.to != nil {
				c.relocs[i].to = &symbol{name: r.to.name, data: slices.Clone(r.to.data)}
			}
			if strings.HasPrefix(r.name, "type:") && r.to == nil {
				m.keep(r.name, objects)
			}
		}
		return
	}
}

// Changed says that the running code of package pkg is now that in object.
func (p *Program) Changed(pkg, object string) {
	p.objects[pkg] = object
	p.changed[pkg] = true
}

// Stale reports whether the files on the list were added one by one, for a
// debugger. All again gives better ones, once it is gone.
func (p *Program) Stale() bool { return p.delta }

// View is a change of the files that the agent has on its list.
type View struct {
	proto.View
	p      *Program
	places map[*place]placeView
	vars   []string
	gone   []string // files not on the list any more
	// Moved are the source files in which other lines belong to code that a
	// debugger knew already: it goes on to find that code at the old lines too.
	Moved []string
	// Behind are functions that a debugger goes on to describe as they were:
	// there is no room for another description. All makes room.
	Behind []string
	// Constants are those that a debugger goes on to show with an old value:
	// it keeps the first that it reads.
	Constants []string
	consts    map[string]string // for Program.consts, or told
}

type placeView struct {
	says  string
	first uint64
	locs  locations
}

// Published says that the agent took over the view.
func (v *View) Published() {
	p := v.p
	for pl, s := range v.places {
		pl.says, pl.first, pl.locs = s.says, s.first, s.locs
	}
	p.delta = !v.Replace
	if v.Replace {
		clear(p.shown)
		clear(p.vars)
	}
	for _, name := range v.vars {
		p.vars[name] = true
	}
	if v.Replace {
		clear(p.told)
		maps.Copy(p.consts, v.consts)
	} else {
		maps.Copy(p.told, v.consts)
	}
	for _, f := range v.Files {
		p.shown[f] = true
	}
	for _, f := range v.gone {
		os.Remove(f)
	}
}

// Dropped removes the files of a view that the agent did not take over.
func (v *View) Dropped() {
	for _, f := range v.Files {
		os.Remove(f)
	}
}

// All returns a view that has everything as it is now, for a debugger that
// attaches later. The packages that changed are hidden in what the linker
// wrote, and described anew.
func (p *Program) All() (*View, error) {
	v := p.view(true)
	changed := p.changedNow()
	err := p.hide(v, changed)
	if err != nil {
		return nil, err
	}
	r := p.reader()
	common := p.image(r, nil)
	images := map[*module]*described{nil: common}
	for _, at := range slices.Sorted(maps.Keys(p.places)) {
		pl := p.places[at]
		if pl.mod == nil && p.own[pl.pkg] && !changed[pl.pkg] {
			continue // in base
		}
		d := common
		if m := pl.mod; m != nil && m.types != nil {
			if d = images[m]; d == nil {
				d = p.image(r, m)
				images[m] = d
			}
		}
		first := pl.at
		if pl.mod == nil && !p.own[pl.pkg] {
			first-- // comes before the one in the program's file
		}
		if err := d.add(v, pl, first, true); err != nil {
			v.Dropped()
			return nil, err
		}
	}
	for _, pkg := range sortedKeys(changed) {
		o, err := r.object(pkg)
		if err != nil {
			v.Dropped()
			return nil, err
		}
		if o != nil {
			common.data = append(common.data, o.units...)
			if err := p.constants(o, v.consts); err != nil {
				v.Dropped()
				return nil, err
			}
		}
	}
	v.vars = sortedKeys(p.globals)
	return v, p.write(v, images)
}

// Hidden returns a view without any of the packages that changed, for when
// All fails: a debugger shows nothing then, and nothing wrong.
func (p *Program) Hidden() (*View, error) {
	v := p.view(true)
	return v, p.hide(v, p.changedNow())
}

// changedNow returns the packages whose debug information in base is not right
// any more.
func (p *Program) changedNow() map[string]bool {
	changed := maps.Clone(p.changed)
	for _, pl := range p.places {
		if pl.mod == nil && pl.target != 0 && p.own[pl.pkg] {
			changed[pl.pkg] = true
		}
	}
	return changed
}

// hide adds base to the view, without the packages.
func (p *Program) hide(v *View, pkgs map[string]bool) error {
	data, err := os.ReadFile(p.base)
	if err != nil {
		return err
	}
	for _, u := range p.x.units {
		if p.own[u.pkg] && pkgs[u.pkg] {
			at, b := p.x.hide(u.unitHeader)
			copy(data[p.x.infoAt+at:], b)
		}
	}
	file := p.newFile()
	v.Files = append(v.Files, file)
	return os.WriteFile(file, data, 0o600)
}

// New returns a view that only adds files, for a debugger that is attached: it
// keeps what it has read. Where a function was described before, the new
// description starts one byte earlier, since a debugger takes the first
// function that an address is in.
func (p *Program) New() (*View, error) {
	v := p.view(false)
	r := p.reader()
	images := map[*module]*described{}
	places := slices.Sorted(maps.Keys(p.places))
	for i, at := range places {
		pl := p.places[at]
		if pl.mod == nil && p.own[pl.pkg] && !p.changed[pl.pkg] && pl.target == 0 {
			continue
		}
		says, _, err := p.describe(r, pl)
		if err != nil {
			return nil, err
		}
		if says == pl.says {
			continue
		}
		// It must not come before the function in front of it, or a debugger
		// takes that for this one.
		before := uint64(0)
		if j, _ := slices.BinarySearch(p.funcs, at); j > 0 {
			before = p.funcs[j-1]
		}
		if i > 0 && places[i-1] >= before {
			prev := p.places[places[i-1]]
			before = prev.first
			if now, ok := v.places[prev]; ok {
				before = now.first
			}
		}
		if pl.first-1 <= before {
			v.Behind = append(v.Behind, pl.was)
			continue
		}
		// A debugger finds the types of a module with the function at its
		// start: whatever describes that has to have them too.
		var m *module
		if pl.mod != nil && pl.mod.types != nil && (pl.says == "" || pl.at == pl.mod.text) {
			m = pl.mod
		}
		d := images[m]
		if d == nil {
			d = p.image(r, m)
			images[m] = d
		}
		if err := d.add(v, pl, pl.first-1, pl.says == ""); err != nil {
			return nil, err
		}
	}
	for pkg := range p.changed {
		// Variables that the program did not have.
		o, err := r.object(pkg)
		if err != nil {
			return nil, err
		}
		if o == nil {
			continue
		}
		now := map[string]string{}
		if err := p.constants(o, now); err != nil {
			return nil, err
		}
		for name, value := range now {
			told, ok := p.told[name]
			if !ok {
				told, ok = p.consts[name]
			}
			if ok && told != value {
				v.consts[name] = value
				if p.consts[name] != value {
					v.Constants = append(v.Constants, name)
				}
			}
		}
		for _, u := range o.units {
			var vars []*symbol
			for _, s := range u.vars {
				if name := variableName(s); p.globals[name] != 0 && !p.vars[name] {
					vars = append(vars, s)
					v.vars = append(v.vars, name)
				}
			}
			if len(vars) == 0 {
				continue
			}
			if images[nil] == nil {
				images[nil] = p.image(r, nil)
			}
			images[nil].data = append(images[nil].data, &unit{pkg: u.pkg, files: u.files, name: u.name, vars: vars})
		}
	}
	slices.Sort(v.Constants)
	return v, p.write(v, images)
}

func (p *Program) view(replace bool) *View {
	v := &View{p: p, places: map[*place]placeView{}, consts: map[string]string{}}
	v.Replace = replace
	if replace {
		for _, f := range sortedKeys(p.shown) {
			if f != p.base { // the others are made from it
				v.gone = append(v.gone, f)
			}
		}
	}
	return v
}

func (p *Program) newFile() string {
	p.files++
	return filepath.Join(p.dir, fmt.Sprintf("patched-%d", p.files))
}

// write writes the images to new files.
func (p *Program) write(v *View, images map[*module]*described) error {
	for _, m := range append([]*module{nil}, p.modules...) {
		d := images[m]
		if d == nil {
			continue
		}
		file := p.newFile()
		v.Files = append(v.Files, file)
		err := d.write(file)
		if err != nil {
			v.Dropped()
			return err
		}
	}
	return nil
}

// describe returns what a debugger should know about the code at pl: the
// function in the newest objects that it is, if there is one, and what tells
// one description from another.
//
// Old code whose function has changed is not described with the lines and
// variables of the new one, nor with its own: its lines are not those of the
// file any more.
func (p *Program) describe(r *reader, pl *place) (says string, f *function, err error) {
	if pl.target != 0 {
		return fmt.Sprintf("replaced by %#x", pl.target), nil, nil
	}
	if pl.name == "" || pl.code == "" {
		return "old", nil, nil
	}
	o, err := r.object(pl.pkg)
	if err != nil {
		return "", nil, err
	}
	if o != nil {
		f = o.funcs[pl.name]
	}
	if f == nil && strings.Contains(pl.name, "[") {
		// An instance of a generic function is in every package that uses it.
		for _, pkg := range sortedKeys(p.changed) {
			if o, err = r.object(pkg); err != nil {
				return "", nil, err
			}
			if o != nil && o.funcs[pl.name] != nil {
				f = o.funcs[pl.name]
				break
			}
		}
	}
	if f == nil || f.id() != pl.code {
		return "old", nil, nil
	}
	return f.lineID(), f, nil
}

// described is an image under construction.
type described struct {
	*image
	p     *Program
	r     *reader
	units []*unit // in the order in which they were added
	funcs map[*unit][]*placed
	data  []*unit // to describe the variables and constants of
	old   []oldCode
}

func (p *Program) image(r *reader, m *module) *described {
	d := &described{p: p, r: r, funcs: map[*unit][]*placed{}}
	d.image = newImage(p.x, func(name string) (uint64, bool) {
		if addr, ok := p.globals[name]; ok {
			return addr, true
		}
		s, ok := p.x.syms[name]
		return s.Value, ok
	}, func(name string) *symbol {
		if m != nil && m.descriptors[name] != nil {
			return m.descriptors[name]
		}
		return r.descriptor(name)
	})
	if m != nil {
		d.types.module = m.types
	}
	return d
}

// add describes the code at pl, from the address first on. all is not set if
// something on the list describes it already.
func (d *described) add(v *View, pl *place, first uint64, all bool) error {
	says, f, err := d.p.describe(d.r, pl)
	if err != nil {
		return err
	}
	now := placeView{says: says, first: first}
	if pl.mod != nil && all {
		d.frame = appendFrame(d.frame, d.x.machine, pl.at, pl.size, pl.pcsp, pl.topFrame)
	}
	if !all {
		now.locs = pl.locs
		if f != nil && f.loc != nil && (!pl.locs.known || f.locID() != pl.locs.id) {
			f = nil // a debugger would use other lists
		}
	}
	if f == nil {
		d.old = append(d.old, oldCode{name: pl.was + "·replaced", from: first, to: pl.at + pl.size, target: pl.target})
		v.places[pl] = now
		return nil
	}
	pd := &placed{function: f, at: pl.at, first: first}
	if all {
		now.locs = locations{known: true, id: f.locID()}
		pd.done = func(locs uint32) {
			now.locs.at = locs
			v.places[pl] = now
		}
	} else {
		pd.locs = &pl.locs.at
		v.places[pl] = now
		if file := f.file(); !slices.Contains(v.Moved, file) {
			v.Moved = append(v.Moved, file)
		}
	}
	if _, ok := d.funcs[f.unit]; !ok {
		d.units = append(d.units, f.unit)
	}
	d.funcs[f.unit] = append(d.funcs[f.unit], pd)
	return nil
}

func (d *described) write(file string) error {
	for _, u := range d.data {
		if _, ok := d.funcs[u]; !ok {
			d.units = append(d.units, u)
			d.funcs[u] = nil
		}
	}
	for _, u := range d.units {
		// A function that is in several places goes into several units. So
		// does one that starts in the function before it: a debugger takes
		// the first line of a unit that is for an address.
		rest := d.funcs[u]
		for data := slices.Contains(d.data, u); data || len(rest) > 0; data = false {
			names := map[string]bool{}
			var now, later []*placed
			end := uint64(0)
			for _, f := range rest { // by address
				if names[f.name] || f.first < end {
					later = append(later, f)
				} else {
					names[f.name] = true
					end = f.at + uint64(len(f.data))
					now = append(now, f)
				}
			}
			if err := d.addUnit(u, now, data); err != nil {
				return err
			}
			rest = later
		}
	}
	d.addOld(d.old)
	return d.image.write(file)
}

// constants adds the constants that o describes, with what tells their values
// apart.
func (p *Program) constants(o *Object, to map[string]string) error {
	if o == nil {
		return nil
	}
	for _, u := range o.units {
		if u.consts == nil {
			continue
		}
		for off := 0; off < len(u.consts.data); {
			d, err := p.x.abbrevs.parseDIE(u.consts.data, off, p.x.ptrSize)
			if err != nil {
				return err
			}
			if v := d.attr(atConstValue); v != nil {
				to[d.str(u.consts.data, atName)] = string(u.consts.data[v.off:v.end])
			}
			off = d.end
		}
	}
	return nil
}

// variableName returns the name of the variable that s describes.
func variableName(s *symbol) string {
	for _, r := range s.relocs {
		if r.typ == rAddr {
			return r.name
		}
	}
	return ""
}

// reader reads the objects that one update needs, each once.
type reader struct {
	p       *Program
	files   map[string]*Object
	missing map[string]bool // packages without one
}

func (p *Program) reader() *reader {
	return &reader{p: p, files: map[string]*Object{}, missing: map[string]bool{}}
}

func (r *reader) read(file, pkg string) (*Object, error) {
	if o := r.files[file]; o != nil {
		return o, nil
	}
	o, err := ReadObject(file, pkg)
	if err == nil {
		r.files[file] = o
	}
	return o, err
}

// object returns the newest object of a package, or nil if there is none.
func (r *reader) object(pkg string) (*Object, error) {
	file := r.p.objects[pkg]
	if file == "" {
		return nil, nil
	}
	return r.read(file, pkg)
}

// descriptor finds a type descriptor.
func (r *reader) descriptor(name string) *symbol {
	for _, file := range sortedKeys(r.files) {
		if s := r.files[file].types[name]; s != nil {
			return s
		}
	}
	// The object of a package has the types that are declared in it.
	pkg := build.SymbolPackage(name)
	if pkg == "" || r.missing[pkg] {
		return nil
	}
	o, err := r.object(pkg)
	if err == nil && o == nil {
		if file := r.p.Archive(pkg); file != "" {
			o, err = r.read(file, pkg)
		}
	}
	if err != nil || o == nil {
		r.missing[pkg] = true
		return nil
	}
	return o.types[name]
}

func hash(parts ...[]byte) string {
	h := sha256.New()
	for _, b := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(b))
		h.Write(b)
	}
	return string(h.Sum(nil)[:16])
}

// numbered are the parts of symbol names that the compiler counts: they are
// others when something is added before them.
var numbered = regexp.MustCompile(`(\.\.stmp_|\.func|\.gowrap|\.deferwrap|-range|\.)\d+`)

// id is equal for two functions that have the same code, going by the bytes
// and by what they refer to.
func (f *function) id() string {
	if f.codeID == "" {
		code := slices.Clone(f.data)
		var refs []byte
		for _, r := range f.relocs {
			if r.size == 0 {
				continue // only for the linker
			}
			clear(code[min(r.off, len(code)):min(r.off+r.size, len(code))])
			refs = fmt.Appendf(refs, "%d %d %d %d %s\n", r.off, r.size, r.typ, r.add, numbered.ReplaceAllString(r.name, "$1#"))
		}
		f.codeID = hash(code, refs)
	}
	return f.codeID
}

// sameCode reports whether code can be f after linking.
func sameCode(f *function, code []byte) bool {
	want := slices.Clone(f.data)
	code = slices.Clone(code)
	for _, r := range f.relocs {
		from, to := min(r.off, len(want)), min(r.off+r.size, len(want))
		clear(want[from:to])
		clear(code[from:to])
	}
	return slices.Equal(want, code)
}

// lineID is equal for two functions with the same id that a debugger should
// show in the same way.
func (f *function) lineID() string {
	if f.infoID == "" {
		f.infoID = hash([]byte(strings.Join(f.unit.files, "\n")), f.info.bytes(), f.lines.bytes(), f.loc.bytes())
	}
	return f.infoID
}

// file returns the name of the source file that f begins in.
func (f *function) file() string {
	if f.lines != nil {
		if n, _, err := firstRow(f.lines.data); err == nil && n > 0 && n <= uint64(len(f.unit.files)) {
			return filepath.Base(f.unit.files[n-1])
		}
	}
	return "?"
}

func (f *function) locID() string { return hash(f.loc.bytes()) }

func (s *symbol) bytes() []byte {
	if s == nil {
		return nil
	}
	return s.data
}

// firstLoc returns the lowest offset in f's location lists that a variable of
// it refers to.
func (f *function) firstLoc() (first int64, ok bool) {
	for _, r := range f.info.relocs {
		if r.to != nil && r.to == f.loc && (!ok || r.add < first) {
			first, ok = r.add, true
		}
	}
	return first, ok
}

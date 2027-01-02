package link

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// ranTask stands for the init tasks of packages that were initialized.
var ranTask = initTask{state: 2}

// Made tells ReadObjFuncs about the variables that its caller sets.
type Made struct {
	Vars []string
	// Again are variables of the host that Funcs, among the functions that
	// ReadObjFuncs adds, compute again. These get a copy of each, ValueOf(v),
	// and everything else goes on with the host's.
	Again, Funcs []string
}

// ReadObjFuncs is a hotgraft addition. It reads one compiled package object
// but adds only the named functions, plus whatever they reference that the
// host does not already provide. Every symbol present in symPtr resolves to
// the host's address, so the new code shares the host's globals, types and
// other functions. Package init is never added, so it is never re-run.
//
// The caller must remove the named functions from symPtr first, otherwise
// they would resolve to the host's old bodies.
//
// funcs may also name initial values of variables (ValueOf).
//
// extra are more compiled packages (archive path, package path) whose code
// may be used for symbols neither the object nor the host has. Only what is
// reached from funcs is loaded. needInit lists the extra packages that code
// was loaded from although they have initialization (a ..inittask) that the
// host never ran: their globals would be uninitialized, so the caller must
// not load the result.
//
// inited lists the packages whose init must not run: the patched ones, and
// those that earlier patches loaded and initialized. When runInit is true, the
// init tasks of the needInit packages are loaded too, and Load runs them
// (dependencies first), as the program would have at startup. The packages in
// imports count as needed even if no code was loaded from them. For Load,
// symPtr gets the init tasks that don't run again.
//
// To patch several packages at once, pass the others' objects at the end of
// extra. If several packages define a symbol, the last one's counts, and that
// of file before all.
//
// The caller sets the variables in made.Vars itself, before anything uses them, or
// they are to be zero. What the object has for them is left out: it can be a
// part of the value, of which the package's init would do the rest.
func ReadObjFuncs(file, pkgPath string, funcs []string, symPtr map[string]uintptr, extra [][2]string, inited map[string]bool, imports []string, runInit bool, set Made) (linker *Linker, needInit []string, err error) {
	linker = initLinker()
	if err := linker.readObj(file, pkgPath); err != nil {
		return nil, nil, err
	}
	for _, e := range extra {
		if err := linker.readObj(e[0], e[1]); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", e[1], err)
		}
	}
	linker.resolveSymbols()
	made := set.Vars
	linker.share(set.Again, set.Funcs)
	for _, name := range made {
		if s, ok := linker.ObjSymbolMap[name]; ok {
			c := *s
			c.Data, c.Reloc = make([]byte, len(s.Data)), nil
			linker.ObjSymbolMap[name] = &c
		}
	}
	linker.initPcHeader()
	linker.useHostTypes = symPtr["runtime.unreachableMethod"] != 0
	// Same prelude as addSymbols: reserve the first word of the data segments
	// so no real symbol sits at offset 0, which funcdata treats as "absent".
	linker.NoPtrData = append(linker.NoPtrData, make([]byte, constants.IntSize)...)
	bytearrayAlign(&linker.NoPtrData, constants.PtrSize)
	linker.NoPtrTypeData = append(linker.NoPtrTypeData, make([]byte, constants.PtrSize)...)
	// The memory of a module begins with Data, and whoever knows where that is,
	// such as package syscall on macOS, would seem to have a pointer to the first
	// variable in it. See Holders in internal/heap.
	linker.Data = append(linker.Data, make([]byte, constants.PtrSize)...)
	for _, name := range funcs {
		linker.addValue(name)
		if _, ok := linker.ObjSymbolMap[name]; !ok {
			return nil, nil, fmt.Errorf("goloader: %s not found in %s", name, file)
		}
		if _, ok := symPtr[name]; ok {
			return nil, nil, fmt.Errorf("goloader: %s is still in the host symbol map", name)
		}
		if _, err := linker.addSymbol(name, symPtr); err != nil {
			return nil, nil, err
		}
	}
	if err := linker.completeTypes(symPtr); err != nil {
		return nil, nil, err
	}
	// uninitialized reports whether pkg has init work that never ran here.
	// A package linked into the host was initialized at startup (the host
	// may still lack its ..inittask symbol, which the linker drops when
	// nothing in it needs to run).
	known := map[string]bool{}
	uninitialized := func(pkg string) bool {
		if _, has := linker.ObjSymbolMap[getInitFuncName(pkg)]; !has || inited[pkg] {
			return false
		}
		host, ok := known[pkg]
		if !ok {
			host = linker.hostHasPackage(symPtr, pkg)
			known[pkg] = host
		}
		return !host
	}
	for _, pkg := range imports {
		if inited[pkg] || slices.Contains(needInit, pkg) || symPtr[getInitFuncName(pkg)] != 0 {
			continue
		}
		if uninitialized(pkg) || linker.Packages[pkg] == nil {
			// Without its archive, the init task is reported as missing.
			needInit = append(needInit, pkg)
		}
	}
	for _, pkg := range linker.order {
		if !uninitialized(pkg) || slices.Contains(needInit, pkg) {
			continue
		}
		prefix := obj.PathToPrefix(pkg) + "."
		for name := range linker.SymMap {
			if strings.HasPrefix(name, prefix) {
				needInit = append(needInit, pkg)
				break
			}
		}
	}
	if runInit && len(needInit) > 0 {
		// The init task of one of these leads to those of the packages it
		// imports (R_INITORDER). Where that is one that ran, but has no
		// symbol to say so, it would be loaded and run again.
		for pkg := range linker.Packages {
			if _, ok := symPtr[getInitFuncName(pkg)]; !ok && !slices.Contains(needInit, pkg) && !uninitialized(pkg) {
				symPtr[getInitFuncName(pkg)] = uintptr(unsafe.Pointer(&ranTask))
			}
		}
		for _, pkg := range needInit {
			task := obj.PathToPrefix(pkg) + "..inittask"
			if _, ok := linker.ObjSymbolMap[task]; !ok {
				linker.SymMap[task] = &obj.Sym{Name: task, Offset: constants.InvalidOffset}
				continue
			}
			if _, err := linker.addSymbol(task, symPtr); err != nil {
				return nil, nil, fmt.Errorf("%s: init: %w", pkg, err)
			}
		}
		// An init task pulls in the init tasks of the packages it depends on
		// (R_INITORDER); those run too, so record them as initialized.
		for _, pkg := range linker.order {
			if _, added := linker.SymMap[obj.PathToPrefix(pkg)+"..inittask"]; added && uninitialized(pkg) && !slices.Contains(needInit, pkg) {
				needInit = append(needInit, pkg)
			}
		}
	}
	if err := linker.completeTypes(symPtr); err != nil { // for the init tasks
		return nil, nil, err
	}
	if maps := linker.leftOutMaps(needInit); len(maps) > 0 {
		return nil, nil, &LeftOutMaps{maps}
	}
	if vars := linker.leftOutVars(needInit, made); len(vars) > 0 {
		return nil, nil, &RestartError{"uses a variable the program was linked without: " + strings.Join(vars, ", ")}
	}
	if c := linker.leftOutC(); len(c) > 0 {
		return nil, nil, &RestartError{"uses C code the program was linked without: " + strings.Join(c, ", ")}
	}
	for name := range linker.CgoImportMap {
		if _, ok := linker.SymMap[name]; !ok {
			delete(linker.CgoImportMap, name)
		}
	}
	if err := linker.sortTypes(symPtr); err != nil {
		return nil, nil, err
	}
	linker.ObjSymbolMap = nil
	return linker, needInit, nil
}

// LeftOutMaps is returned by ReadObjFuncs when the code uses global maps that
// the host was linked without. The compiler puts the code that fills a large
// map in a function of its own, which the linker leaves out with the map if
// nothing uses it. The package's init ran without it, so the map would be
// empty.
type LeftOutMaps struct{ Names []string }

func (e *LeftOutMaps) Error() string {
	return "uses a map the program was linked without: " + strings.Join(e.Names, ", ")
}

// leftOutMaps lists such maps among the added symbols. The init of the
// packages in inited is loaded too, and fills theirs.
func (linker *Linker) leftOutMaps(inited []string) []string {
	var out []string
	for name, sym := range linker.SymMap {
		if sym.Offset == constants.InvalidOffset {
			continue // the host's
		}
		for _, r := range sym.Reloc {
			// The map holds on to the function that fills it.
			pkg, _, ok := strings.Cut(r.SymName, ".map.init.")
			if ok && r.Type == reloctype.R_KEEP && !slices.ContainsFunc(inited, func(p string) bool { return obj.PathToPrefix(p) == pkg }) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// leftOutC lists what the code uses of its package's C code that the host does
// not have. cgo declares a C function as a variable of one byte, with the name of
// the function (go:linkname). The Go linker takes the C one for it, but here that
// would be a new variable, and a call would run what is in it.
func (linker *Linker) leftOutC() []string {
	var out []string
	for _, name := range linker.cgoStatic {
		if sym := linker.SymMap[name]; sym != nil && sym.Offset != constants.InvalidOffset {
			out = append(out, "C."+cgoWrapper.ReplaceAllString(name, "$2"))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// cgoWrapper is what cgo puts before the name of a C function. C.CString uses
// C.malloc through one with a longer name.
var cgoWrapper = regexp.MustCompile(`^_cgo_[0-9a-f]{12}_C2?func_(_C(malloc$))?`)

// leftOutVars lists the added variables that are missing what their package's
// init computed. In
//
//	var conf = &Config{Port: port()}
//
// the compiler lays out conf as a pointer to a Config that has a name of its
// own, and init stores the port in that. If nothing uses conf, the linker
// leaves it out, and only it. Code that is the first to use it gets another
// Config with it, in which the port is zero, since init is over. The init of
// the packages in inited runs after this, with what is loaded. Those in made are
// not missing anything.
func (linker *Linker) leftOutVars(inited, made []string) []string {
	added := func(name string) *obj.Sym {
		if sym := linker.SymMap[name]; sym != nil && sym.Offset != constants.InvalidOffset && !symkind.IsText(sym.Kind) && !symkind.IsROData(sym.Kind) {
			return sym
		}
		return nil
	}
	missed := map[string]bool{} // init stored something in the host's one
	for pkg := range linker.Packages {
		prefix := obj.PathToPrefix(pkg) + "."
		if init := linker.ObjSymbolMap[prefix+"init"]; init != nil && !slices.Contains(inited, pkg) {
			for _, r := range init.Reloc {
				if strings.HasPrefix(r.SymName, prefix) && added(r.SymName) != nil && !slices.Contains(made, r.SymName) {
					missed[r.SymName] = true
				}
			}
		}
	}
	if len(missed) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var leads func(name string) bool // to one of those
	leads = func(name string) bool {
		sym := added(name)
		if sym == nil || seen[name] {
			return missed[name]
		}
		seen[name] = true
		for _, r := range sym.Reloc {
			if leads(r.SymName) {
				missed[name] = true
			}
		}
		return missed[name]
	}
	var out []string
	for name := range linker.SymMap {
		if leads(name) && !strings.Contains(name, "..stmp_") { // the compiler's names for what has none
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		out = slices.Collect(maps.Keys(missed))
	}
	slices.Sort(out)
	return out
}

// HostUses returns the names of the host's symbols that the init of the
// packages pkgs refers to, directly or in the code that the linker has for it,
// and those of the variables in made.
func (linker *Linker) HostUses(pkgs, made []string) []string {
	var out []string
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		sym := linker.SymMap[name]
		if seen[name] || sym == nil {
			return
		}
		seen[name] = true
		if sym.Offset == constants.InvalidOffset || slices.Contains(made, name) {
			out = append(out, name)
			return
		}
		for _, r := range sym.Reloc {
			visit(r.SymName)
		}
	}
	for _, pkg := range pkgs {
		visit(getInitFuncName(pkg))
	}
	return out
}

// InitUses returns the names of all symbols that the init of the packages pkgs
// and the functions funcs refer to, directly or in the code that the linker has
// for it. host are those of the host among them, of which it has none.
func (linker *Linker) InitUses(pkgs, funcs []string) (all []string, host map[string]bool) {
	host = map[string]bool{}
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		all = append(all, name)
		sym := linker.SymMap[name]
		if sym == nil || sym.Offset == constants.InvalidOffset {
			host[name] = true
			return
		}
		for _, r := range sym.Reloc {
			visit(r.SymName)
		}
	}
	for _, pkg := range pkgs {
		visit(getInitFuncName(pkg))
	}
	for _, f := range funcs {
		visit(f)
	}
	return all, host
}

// ReadObjSymbols is a hotgraft addition. It reads one compiled package object
// and returns its symbols with relocation targets resolved to names, for
// comparing two compilations of the same package. What that has no use for is
// left out: the debug information, and of the functions' tables all but the
// first file name and the names of the funcdata. PCLine is a hash, which tells
// whether the lines are the same.
func ReadObjSymbols(file, pkgPath string) (map[string]*obj.ObjSymbol, error) {
	linker := initLinker()
	if err := linker.readObj(file, pkgPath); err != nil {
		return nil, err
	}
	linker.resolveSymbols()
	return compact(linker.ObjSymbolMap), nil
}

// compact returns the symbols without what ReadObjSymbols leaves out. Nothing
// in them refers to the contents of the file: a name or a few bytes of data
// would keep all of it in memory.
func compact(syms map[string]*obj.ObjSymbol) map[string]*obj.ObjSymbol {
	size, zeros := 0, 0
	for name, s := range syms {
		switch {
		case isDwarf(name):
			delete(syms, name)
		case isZero(s.Kind):
			zeros = max(zeros, len(s.Data))
		default:
			size += len(s.Data)
		}
		if s.Func != nil {
			size += sha256.Size
		}
	}
	data, zero := make([]byte, 0, size), make([]byte, zeros)
	names := make(map[string]string, len(syms))
	clone := func(name string) string {
		if n, ok := names[name]; ok {
			return n
		}
		n := strings.Clone(name)
		names[n] = n
		return n
	}
	out := make(map[string]*obj.ObjSymbol, len(syms))
	for name, s := range syms {
		c := &obj.ObjSymbol{Name: clone(s.Name), Kind: s.Kind, DupOK: s.DupOK, Size: s.Size, Type: clone(s.Type), ABI: s.ABI, Weak: s.Weak}
		if isZero(s.Kind) {
			c.Data = zero[:len(s.Data):len(s.Data)]
		} else {
			n := len(data)
			data = append(data, s.Data...)
			c.Data = data[n:len(data):len(data)]
		}
		if len(s.Reloc) > 0 {
			c.Reloc = slices.Clone(s.Reloc)
			for i, r := range c.Reloc {
				c.Reloc[i].SymName = clone(r.SymName)
			}
		}
		if f := s.Func; f != nil {
			c.Func = &obj.FuncInfo{Args: f.Args, Locals: f.Locals, FuncID: f.FuncID, FuncFlag: f.FuncFlag, StartLine: f.StartLine}
			for _, d := range f.FuncData {
				c.Func.FuncData = append(c.Func.FuncData, clone(d))
			}
			if len(f.File) > 0 {
				c.Func.File = []string{clone(f.File[0])}
			}
			n, sum := len(data), sha256.Sum256(f.PCLine)
			data = append(data, sum[:]...)
			c.Func.PCLine = data[n:len(data):len(data)]
		}
		out[clone(name)] = c
	}
	return out
}

// isDwarf reports whether a symbol is debug information (dwarf.InfoPrefix and
// the others). That of functions has no name and is not read at all.
func isDwarf(name string) bool {
	return strings.HasPrefix(name, "go:info.") || strings.HasPrefix(name, "go:constinfo.") || strings.HasPrefix(name, "go:cuinfo.")
}

// isZero reports whether symbols of the kind are all zeros at first: the
// object has only their size.
func isZero(kind int) bool {
	return kind == symkind.SBSS || kind == symkind.SNOPTRBSS || kind == symkind.STLSBSS
}

// hostHasPackage reports whether the host was linked with pkg, so that its init
// is over. A symbol with the name of the package does not say that: the runtime
// defines functions for others with go:linkname, and the host can have
// os/signal.signal_ignored without os/signal. But if init has something to do,
// the host has the function that does it, or a patch brought it.
func (linker *Linker) hostHasPackage(symPtr map[string]uintptr, pkg string) bool {
	prefix := obj.PathToPrefix(pkg) + "."
	if _, ok := symPtr[prefix+".inittask"]; ok {
		return true
	}
	if task := linker.ObjSymbolMap[prefix+".inittask"]; task != nil {
		for _, r := range task.Reloc {
			if fn := linker.ObjSymbolMap[r.SymName]; fn != nil && symkind.IsText(fn.Kind) {
				_, ok := symPtr[r.SymName]
				return ok
			}
		}
	}
	for name := range symPtr {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// isTypelink reports whether sym is a type descriptor for the runtime and for
// later modules to find. From Go 1.28 the compiler marks one as weak if the
// package only allocates values of the type, such as the array of a slice
// literal: the functions that compare and hash the values are missing. As the
// linker does, the loader keeps those apart from the others. If a later patch
// got one, comparing two interfaces with such arrays would panic. Two
// descriptors of a type do no harm here: code to which it matters which type a
// value has makes the compiler write a full one, and those are shared.
func isTypelink(sym *obj.Sym) bool { return isTypeName(sym.Name) && !sym.Weak }

// isGlobalVar reports whether sym is a package-level variable (not type,
// string, funcdata or other compiler-generated data).
func isGlobalVar(sym *obj.Sym) bool {
	if !(symkind.IsData(sym.Kind) || symkind.IsNoPtrData(sym.Kind) || sym.Kind == symkind.SBSS || sym.Kind == symkind.SNOPTRBSS) {
		return false
	}
	name := sym.Name
	if strings.Contains(name, "..") || strings.Contains(name, ":") || strings.Contains(name, "·") || strings.HasSuffix(name, ".inittask") {
		return false
	}
	i := strings.LastIndexByte(name, '.')
	return i > 0 && i < len(name)-1
}

// MethodNames returns the names of the methods in the type descriptor at typ:
// the exported ones as they are, the others after the symbol prefix of their
// package ("example.com/app.run").
func MethodNames(typ uintptr) []string {
	t := (*_type)(adduintptr(typ, 0))
	var out []string
	for i := range t.methods() {
		n := t.methods()[i].fullName(t)
		if !isExported(n.name) {
			n.name = obj.PathToPrefix(n.pkg) + "." + n.name
		}
		out = append(out, n.name)
	}
	return out
}

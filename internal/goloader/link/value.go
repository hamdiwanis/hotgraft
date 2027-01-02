package link

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"errors"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

// hotgraft: the initial value of a variable the host has. A module's code
// links to the host's variable, so the value in the object needs a name of its
// own: ValueOf(name), among the functions that ReadObjFuncs adds, loads it as
// data of the module (CodeModule.Values).

const valueSuffix = "·value"

// ValueOf returns the name under which ReadObjFuncs adds the initial value of
// the variable name.
func ValueOf(name string) string { return name + valueSuffix }

// addValue makes the symbol ValueOf(v) from v, if name is that.
func (linker *Linker) addValue(name string) {
	v, ok := strings.CutSuffix(name, valueSuffix)
	if !ok {
		return
	}
	if typ, ok := strings.CutPrefix(v, layoutPrefix); ok {
		linker.addLayout(typ)
		return
	}
	if linker.ObjSymbolMap[name] != nil {
		return // from share
	}
	if m, ok := strings.CutPrefix(v, methodPrefix); ok {
		linker.addMethod(m)
		return
	}
	if s, ok := linker.ObjSymbolMap[v]; ok {
		c := *s
		c.Name = name
		linker.ObjSymbolMap[name] = &c
	}
}

// share makes the functions funcs refer to ValueOf(v) in place of each variable v
// in vars. The values of those are left out: funcs compute them.
func (linker *Linker) share(vars, funcs []string) {
	as := map[string]string{}
	for _, v := range vars {
		if s, ok := linker.ObjSymbolMap[v]; ok {
			c := *s
			c.Name, c.Data, c.Reloc = ValueOf(v), make([]byte, len(s.Data)), nil
			linker.ObjSymbolMap[c.Name] = &c
			as[v] = c.Name
		}
	}
	for _, f := range funcs {
		s, ok := linker.ObjSymbolMap[f]
		if !ok || len(as) == 0 {
			continue
		}
		c := *s
		c.Reloc = slices.Clone(s.Reloc)
		for i, r := range c.Reloc {
			if name, ok := as[r.SymName]; ok {
				c.Reloc[i].SymName = name
			}
		}
		linker.ObjSymbolMap[f] = &c
	}
}

// HostTypes returns a function that finds the type or itab with a symbol name
// ("type:int", "go:itab.*main.T,io.Reader") that code of the program and of
// earlier modules has, 0 if there is none. symPtr has those of the modules.
// RegSymbol has to run before.
func HostTypes(symPtr map[string]uintptr) func(name string) uintptr {
	linker := &Linker{useHostTypes: true} // for its index of the itabs
	known := maps.Clone(symPtr)
	return func(name string) uintptr {
		linker.fromHost(name, known)
		return known[name]
	}
}

// Data returns the memory that holds the module's data, string constants too,
// from start up to end.
func (cm *CodeModule) Data() (start, end uintptr) {
	return uintptr(cm.dataBase), uintptr(cm.dataBase) + uintptr(cm.dataSeg.length)
}

// HostData returns the parts of the host's image that hold data, read-only or
// not, each from its start up to its end. symPtr is from RegSymbol.
func HostData(symPtr map[string]uintptr) ([][2]uintptr, error) {
	path := "/proc/self/exe" // see RegSymbol
	if runtime.GOOS != "linux" {
		var err error
		if path, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	syms, err := hostSymbols(path)
	if err != nil {
		return nil, err
	}
	var off uintptr
	found := false
	for _, s := range syms {
		if s.Name == constants.OsStdout {
			off, found = symPtr[s.Name]-uintptr(s.Addr), true
		}
	}
	if !found {
		return nil, errors.New("no symbol for os.Stdout")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][2]uintptr
	add := func(addr, size uint64) {
		if size > 0 {
			out = append(out, [2]uintptr{uintptr(addr) + off, uintptr(addr+size) + off})
		}
	}
	if ef, err := elf.NewFile(f); err == nil {
		for _, s := range ef.Sections {
			if s.Flags&elf.SHF_ALLOC != 0 && s.Flags&(elf.SHF_EXECINSTR|elf.SHF_TLS) == 0 {
				add(s.Addr, s.Size)
			}
		}
		return out, nil
	}
	if mf, err := macho.NewFile(f); err == nil {
		for _, s := range mf.Sections {
			if s.Seg == "__DATA" || s.Seg == "__DATA_CONST" || s.Seg == "__TEXT" && s.Name != "__text" {
				add(s.Addr, s.Size)
			}
		}
		return out, nil
	}
	pf, err := pe.NewFile(f)
	if err != nil {
		return nil, err
	}
	var base uint64
	switch h := pf.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		base = h.ImageBase
	case *pe.OptionalHeader32:
		base = uint64(h.ImageBase)
	}
	const cntInit, cntUninit, memExecute, memDiscardable = 0x40, 0x80, 0x20000000, 0x02000000
	for _, s := range pf.Sections {
		if s.Characteristics&(cntInit|cntUninit) != 0 && s.Characteristics&(memExecute|memDiscardable) == 0 {
			add(base+uint64(s.VirtualAddress), uint64(s.VirtualSize))
		}
	}
	return out, nil
}

// UnprotectData makes data at addr writable, if it is in host, which is from
// HostData. restore undoes that. The data of patches is in memory that stays
// writable.
func UnprotectData(host [][2]uintptr, addr, size uintptr) (restore func() error, err error) {
	for _, r := range host {
		if r[0] <= addr && addr < r[1] {
			return mmap.Unprotect(addr, size)
		}
	}
	return func() error { return nil }, nil
}

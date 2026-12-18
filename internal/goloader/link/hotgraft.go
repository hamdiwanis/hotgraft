package link

import (
	"fmt"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

// ReadObjFuncs is a hotgraft addition. It reads one compiled package object
// but adds only the named functions, plus whatever they reference that the
// host does not already provide. Every symbol present in symPtr resolves to
// the host's address, so the new code shares the host's globals, types and
// other functions. Package init is never added, so it is never re-run.
//
// The caller must remove the named functions from symPtr first, otherwise
// they would resolve to the host's old bodies.
//
// extra are more compiled packages (archive path, package path) whose code
// may be used for symbols neither the object nor the host has. Only what is
// reached from funcs is loaded. needInit lists the extra packages that code
// was loaded from although they have initialization (a ..inittask) that the
// host never ran: their globals would be uninitialized, so the caller must
// not load the result.
func ReadObjFuncs(file, pkgPath string, funcs []string, symPtr map[string]uintptr, extra [][2]string) (linker *Linker, needInit []string, err error) {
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
	linker.initPcHeader()
	// Same prelude as addSymbols: reserve the first word of the data segments
	// so no real symbol sits at offset 0, which funcdata treats as "absent".
	linker.NoPtrData = append(linker.NoPtrData, make([]byte, constants.IntSize)...)
	bytearrayAlign(&linker.NoPtrData, constants.PtrSize)
	linker.NoPtrTypeData = append(linker.NoPtrTypeData, make([]byte, constants.PtrSize)...)
	for _, name := range funcs {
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
	for _, e := range extra {
		pkg := e[1]
		if _, has := linker.ObjSymbolMap[pkg+"..inittask"]; !has {
			continue
		}
		// A package linked into the host was initialized at startup (the
		// host may still lack its ..inittask symbol, which the linker drops
		// when nothing in it needs to run).
		if hostHasPackage(symPtr, pkg) {
			continue
		}
		for name := range linker.SymMap {
			if strings.HasPrefix(name, pkg+".") {
				needInit = append(needInit, pkg)
				break
			}
		}
	}
	for name := range linker.CgoImportMap {
		if _, ok := linker.SymMap[name]; !ok {
			delete(linker.CgoImportMap, name)
		}
	}
	linker.ObjSymbolMap = nil
	return linker, needInit, nil
}

// ReadObjSymbols is a hotgraft addition. It reads one compiled package object
// and returns its symbols with relocation targets resolved to names, for
// comparing two compilations of the same package.
func ReadObjSymbols(file, pkgPath string) (map[string]*obj.ObjSymbol, error) {
	linker := initLinker()
	if err := linker.readObj(file, pkgPath); err != nil {
		return nil, err
	}
	linker.resolveSymbols()
	return linker.ObjSymbolMap, nil
}

// hostHasPackage reports whether the host binary contains any symbol of pkg.
func hostHasPackage(symPtr map[string]uintptr, pkg string) bool {
	prefix := pkg + "."
	for name := range symPtr {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

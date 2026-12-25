//go:build go1.21 && !go1.29
// +build go1.21,!go1.29

package link

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

type initTask struct {
	state uint32 // 0 = uninitialized, 1 = in progress, 2 = done
	nfns  uint32
	// followed by nfns pcs, uintptr sized, one per init function to run
}

const (
	_InitTaskSuffix = "..inittask"
	_InitFunction   = ".init"

	_InitTaskSize = int(unsafe.Sizeof(initTask{}))
)

func getInitFuncName(packageName string) string {
	return obj.PathToPrefix(packageName) + _InitTaskSuffix
}

func isInitTaskName(name string) bool {
	return strings.HasSuffix(name, _InitTaskSuffix)
}

func isInitFuncName(funcName string) bool {
	if strings.HasSuffix(funcName, _InitFunction) {
		return true
	}
	exp, _ := regexp.Compile(`.init.\s+`)
	return exp.MatchString(funcName)
}

func isNeedInitTaskInPlugin(name string) bool {
	return isInitTaskName(name)
}

func fakeInit() {}

func doInit(ptr, fakeInitPtr uintptr) {
	p := adduintptr(ptr, 0)
	task := *(*initTask)(p)
	if task.nfns != 0 {
		if ptr < firstmoduledata.text || ptr > firstmoduledata.etext {
			// if a xxx.init.x in runtime environment, replace it with fake init
			for i := uint32(0); i < task.nfns; i++ {
				funcAddr := ptr + uintptr(_InitTaskSize) + uintptr(i*constants.PtrSize)
				addr := *(*uintptr)(unsafe.Pointer(funcAddr))
				if addr >= firstmoduledata.text && addr <= firstmoduledata.etext {
					*(*uintptr)(unsafe.Pointer(funcAddr)) = fakeInitPtr
				}
			}
		}
		doInit1(p)
	}
}

// initOrder lists the loaded packages, each after the packages it imports.
// hotgraft: upstream started at one package that no other one imports, chosen
// at random if there were several, and never initialized the rest.
func (linker *Linker) initOrder() []string {
	var order []string
	seen := map[string]bool{}
	var visit func(pkgPath string)
	visit = func(pkgPath string) {
		pkg, ok := linker.Packages[pkgPath]
		if !ok || seen[pkgPath] {
			return
		}
		seen[pkgPath] = true
		for _, imported := range pkg.ImportPkgs {
			visit(imported)
		}
		order = append(order, pkgPath)
	}
	paths := make([]string, 0, len(linker.Packages))
	for pkgPath := range linker.Packages {
		paths = append(paths, pkgPath)
	}
	sort.Strings(paths)
	for _, pkgPath := range paths {
		visit(pkgPath)
	}
	return order
}

func (linker *Linker) doInitialize(symPtr, symbolMap map[string]uintptr) error {
	fakeInitPtr := reflect.ValueOf(fakeInit).Pointer()
	for _, pkgPath := range linker.initOrder() {
		if ptr, ok := symbolMap[getInitFuncName(pkgPath)]; ok {
			doInit(ptr, fakeInitPtr)
		}
	}
	return nil
}

//go:inline
func isInSymPtrMap(symPtr map[string]uintptr, name string) bool {
	_, ok := symPtr[name]
	return ok
}

func isRelocSymbolsExist(symbolMap map[string]*obj.ObjSymbol, symbolName string, symPtr map[string]uintptr) bool {
	symbol := symbolMap[symbolName]
	retValue := true
	for _, reloc := range symbol.Reloc {
		name := reloc.SymName
		if isInitTaskName(name) {
		} else if isInitFuncName(name) {
			if isInSymPtrMap(symPtr, name) {
				if !isRelocSymbolsExist(symbolMap, name, symPtr) {
					delete(symPtr, name)
					retValue = false
				}
			} else {
				retValue = false
			}
		} else {
			if strings.HasSuffix(name, constants.GOTPCRELSuffix) {
				name = strings.TrimSuffix(name, constants.GOTPCRELSuffix)
			}
			if !isInSymPtrMap(symPtr, name) && !isStringTypeName(name) &&
				!isTypeName(name) && !isItabName(name) && name != constants.EmptyString &&
				reloc.Type != reloctype.R_CALL|reloctype.R_WEAK {
				retValue = false
			}
		}
	}

	if !retValue {
		if _, ok := symPtr[symbolName]; ok {
			delete(symPtr, symbolName)
		}
	}
	return retValue
}

func isCompleteInitialization(linker *Linker, name string, symPtr map[string]uintptr) bool {
	retValue := true
	if _, ok := linker.ObjSymbolMap[name]; ok && !isRelocSymbolsExist(linker.ObjSymbolMap, name, symPtr) {
		retValue = false
	}
	return retValue
}

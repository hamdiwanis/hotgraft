//go:build go1.8 && !go1.27
// +build go1.8,!go1.27

package link

import (
	"unsafe"
)

func additabs(module *moduledata) {
	lock(itabLock)
	for _, it := range module.itablinks {
		itabAdd(it)
	}
	unlock(itabLock)
}

func regsiterItablinks(symPtr map[string]uintptr) {
	module := firstmoduledata
	for _, it := range module.itablinks {
		if name := getItabName(it); symPtr[name] == 0 {
			symPtr[name] = uintptr(unsafe.Pointer(it))
		}
	}
}

func (linker *Linker) AddItabLink(codeModule *CodeModule, symbolMap map[string]uintptr) {
	for symbolName, _ := range linker.SymMap {
		//fill itablinks
		if isItabName(symbolName) {
			codeModule.module.itablinks = append(codeModule.module.itablinks, (*itab)(adduintptr(symbolMap[symbolName], 0)))
		}
	}
}

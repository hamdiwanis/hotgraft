//go:build go1.8 && !go1.27
// +build go1.8,!go1.27

package link

import (
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
)

// eachTypelink calls f with the type descriptors that the runtime lists for
// md (hotgraft: typelinksRegister upstream).
func eachTypelink(md *moduledata, f func(*_type)) {
	for _, tl := range md.typelinks {
		f((*_type)(adduintptr(md.types, int(tl))))
	}
}

// typemapKey is what stands for the type at offset off of md in md.typemap.
func typemapKey(md *moduledata, off typeOff) typeOff { return off }

func (linker *Linker) AddTypeLink(codeModule *CodeModule) {
	module := codeModule.module
	for name, symbol := range linker.SymMap {
		if isTypeName(name) && symbol.Offset != constants.InvalidOffset {
			typeOff := int32(codeModule.dataBase + symbol.Offset - int(module.types))
			module.typelinks = append(module.typelinks, typeOff)
		}
	}
	slices.Sort(module.typelinks) // hotgraft: see sortTypes
}

func removeModuleToTypelinks(md *moduledata) {}

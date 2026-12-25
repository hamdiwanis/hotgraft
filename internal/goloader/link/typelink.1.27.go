//go:build go1.27 && !go1.29
// +build go1.27,!go1.29

package link

import (
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
)

func (t *_type) DescriptorSize() int { return _DescriptorSize(t) }

// eachTypelink calls f with the type descriptors that the runtime lists for
// md (hotgraft: typelinksRegister upstream).
func eachTypelink(md *moduledata, f func(*_type)) {
	p := md.types + constants.PtrSize
	for p < md.types+md.typedesclen {
		p = alignUp(p, constants.PtrSize)
		typ := (*_type)(unsafe.Pointer(p))
		f(typ)
		p += uintptr(typ.DescriptorSize())
	}
}

// typemapKey is what stands for the type at offset off of md in md.typemap.
func typemapKey(md *moduledata, off typeOff) *_type { return (*_type)(adduintptr(md.types, int(off))) }

func (linker *Linker) AddTypeLink(codeModule *CodeModule) {
	codeModule.module.typedesclen = uintptr(len(linker.NoPtrTypeData))
}

func removeModuleToTypelinks(md *moduledata) {
	lock(moduleToTypelinksLock)
	delete(*moduleToTypelinks, md)
	unlock(moduleToTypelinksLock)
}

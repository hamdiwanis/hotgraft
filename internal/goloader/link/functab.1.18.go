//go:build go1.18 && !go1.29
// +build go1.18,!go1.29

package link

import (
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

type functab struct {
	entry   uint32
	funcoff uint32
}

func initfunctab(entry, funcoff, text uintptr) functab {
	functabdata := functab{
		entry:   uint32(entry - text),
		funcoff: uint32(funcoff),
	}
	return functabdata
}

func addfuncdata(module *moduledata, Func *obj.Func, _func *_func) {
	funcdata := make([]uint32, 0)
	for _, v := range Func.FuncData {
		if v != 0 {
			funcdata = append(funcdata, (uint32)(v))
		} else {
			funcdata = append(funcdata, ^uint32(0))
		}
	}
	append2Slice(&module.pclntable, uintptr(unsafe.Pointer(&funcdata[0])), constants.Uint32Size*int(_func.Nfuncdata))
}

//go:inline
func getFuncdataSize(_func *_func) int {
	return constants.Uint32Size * int(_func.Nfuncdata)
}

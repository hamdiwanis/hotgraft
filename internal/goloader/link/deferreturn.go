//go:build go1.14 && !go1.29
// +build go1.14,!go1.29

package link

import (
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/sys"
	"fmt"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
)

// hotgraft: like cmd/link (computeDeferReturn), whatever funcdata the function
// has. Upstream looked only at functions with more entries than the index of
// the open-coded defers' data. One without parameters whose defers are not
// open-coded has fewer, and a panic recovered in it threw "no deferreturn".
func (linker *Linker) addDeferReturn(_func *_func, module *moduledata) (err error) {
	funcName := getfuncname(_func, module)
	sym := linker.SymMap[funcName]
	if sym.Func != nil {
		for _, r := range sym.Reloc {
			if r.SymName == constants.RuntimeDeferReturn && reloctype.IsDirectCall(r.Type) {
				//../cmd/link/internal/ld/pcln.go:pclntab
				switch linker.Arch.Name {
				case sys.Arch386.Name, sys.ArchAMD64.Name:
					_func.Deferreturn = uint32(r.Offset) - uint32(sym.Offset) - 1
				case sys.ArchARM.Name, sys.ArchARM64.Name:
					_func.Deferreturn = uint32(r.Offset) - uint32(sym.Offset)
				default:
					err = fmt.Errorf("not support arch:%s", linker.Arch.Name)
				}
				break
			}
		}
	}
	return err
}

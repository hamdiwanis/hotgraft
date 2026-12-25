//go:build go1.16 && !go1.29
// +build go1.16,!go1.29

package link

import "github.com/hamdiwanis/hotgraft/internal/goloader/obj"

func adaptPCFile(linker *Linker, symbol *obj.ObjSymbol) {
}

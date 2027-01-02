package link

import (
	"reflect"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// This file is a hotgraft addition. A descriptor of the program can't get a
// method that it was compiled without: its name would have to be among the
// program's. But reflect.Value.MethodByName can find one that is somewhere
// else. What that needs is loaded as data under a name of its own (MethodOf):
// the address of the type of the method, and of the function that interfaces
// call, as the new descriptor in the object has them. So both are the
// program's, if it has them, or come with the patch.

const methodPrefix = "method·"

// MethodOf returns the name under which ReadObjFuncs adds the exported method of
// the type with the symbol name typ.
func MethodOf(typ, name string) string { return ValueOf(methodPrefix + name + "·" + typ) }

// Method returns the type and the code of MethodOf(typ, name) in the module. ok
// is false if it was not loaded.
func (cm *CodeModule) Method(typ, name string) (t reflect.Type, code uintptr, ok bool) {
	p := cm.Values[methodPrefix+name+"·"+typ]
	if p == 0 {
		return nil, 0, false
	}
	m := (*[2]uintptr)(adduintptr(p, 0))
	return toType(m[0]), m[1], m[0] != 0 && m[1] != 0
}

// toType returns the type with the descriptor at p.
func toType(p uintptr) reflect.Type {
	var v any
	(*[2]uintptr)(unsafe.Pointer(&v))[0] = p
	return reflect.TypeOf(v)
}

// addMethod makes the symbol MethodOf(typ, name), with what is in s behind
// methodPrefix. It adds nothing if the objects don't have the method.
func (linker *Linker) addMethod(s string) {
	name, typ, _ := strings.Cut(s, "·")
	d, ok := linker.ObjSymbolMap[typ]
	if !ok {
		return
	}
	at := map[int]obj.Reloc{}
	for _, r := range d.Reloc {
		at[r.Offset] = r
	}
	for _, r := range d.Reloc {
		// An internal/abi.Method: the name, its type, and the two functions.
		n := linker.ObjSymbolMap[at[r.Offset-4].SymName]
		if r.Type != reloctype.R_METHODOFF || n == nil || !strings.HasPrefix(n.Name, constants.TypeNameDataPrefix) || decodeName(n.Data) != name {
			continue
		}
		c := &obj.ObjSymbol{Name: MethodOf(typ, name), Kind: symkind.SNOPTRDATA, Size: 2 * constants.PtrSize, Data: make([]byte, 2*constants.PtrSize)}
		for i, to := range []string{r.SymName, at[r.Offset+4].SymName} {
			c.Reloc = append(c.Reloc, obj.Reloc{Offset: i * constants.PtrSize, Size: constants.PtrSize, Type: reloctype.R_ADDR, SymName: to})
		}
		linker.ObjSymbolMap[c.Name] = c
		return
	}
}

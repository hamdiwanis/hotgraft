package link

import (
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/gcprog"
	"fmt"
	"sort"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

func generateGcData(linker *Linker, codeModule *CodeModule, symbolMap map[string]uintptr, w *gcprog.Writer, sym *obj.Sym) error {
	module := codeModule.module
	//if symbol is in loader, ignore generate gc data
	if symbolMap[sym.Name] < module.data || symbolMap[sym.Name] > module.ebss {
		return nil
	}
	objsym := linker.SymMap[sym.Name]
	typeName := objsym.Type
	if len(typeName) == 0 {
		// hotgraft: upstream takes it for one without pointers.
		return fmt.Errorf("the type of %s is not known", sym.Name)
	}
	off := int64(symbolMap[sym.Name] - module.data)
	if sym.Kind == symkind.SBSS {
		off = off - int64(module.bss-module.data)
	}
	if ptr, ok := symbolMap[typeName]; ok {
		typ := (*_type)(adduintptr(ptr, 0))
		gcDataAddType(linker, w, off, typ)
	} else {
		return fmt.Errorf("type:%s not found\n", typeName)
	}
	return nil
}

func sortSym(symMap map[string]*obj.Sym, kindFunc func(k int) bool) []*obj.Sym {
	symbols := make([]*obj.Sym, 0)
	for _, sym := range symMap {
		if kindFunc(sym.Kind) {
			symbols = append(symbols, sym)
		}
	}
	// hotgraft: upstream keeps one for each offset, so a variable of size zero
	// can hide the one after it from the garbage collector.
	sort.Slice(symbols, func(i, j int) bool { return symbols[i].Offset < symbols[j].Offset })
	return symbols
}

func (linker *Linker) addgcdata(codeModule *CodeModule, symbolMap map[string]uintptr) error {
	module := codeModule.module
	w := gcprog.Writer{}
	w.Init(func(x byte) {
		codeModule.gcdata = append(codeModule.gcdata, x)
	})
	for _, sym := range sortSym(linker.SymMap, symkind.IsData) {
		err := generateGcData(linker, codeModule, symbolMap, &w, sym)
		if err != nil {
			return err
		}
	}
	w.ZeroUntil(int64(module.edata-module.data) / int64(linker.Arch.PtrSize))
	w.End()
	module.gcdata = (*sliceHeader)(unsafe.Pointer(&codeModule.gcdata)).Data
	module.gcdatamask = progToPointerMask((*byte)(adduintptr(module.gcdata, 0)), module.edata-module.data)

	w = gcprog.Writer{}
	w.Init(func(x byte) {
		codeModule.gcbss = append(codeModule.gcbss, x)
	})

	for _, sym := range sortSym(linker.SymMap, symkind.IsBss) {
		err := generateGcData(linker, codeModule, symbolMap, &w, sym)
		if err != nil {
			return err
		}
	}
	w.ZeroUntil(int64(module.ebss-module.bss) / int64(linker.Arch.PtrSize))
	w.End()
	module.gcbss = (*sliceHeader)(unsafe.Pointer(&codeModule.gcbss)).Data
	module.gcbssmask = progToPointerMask((*byte)(adduintptr(module.gcbss, 0)), module.ebss-module.bss)
	return nil
}

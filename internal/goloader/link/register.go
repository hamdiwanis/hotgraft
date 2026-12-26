package link

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
)

func registerType(t *_type, symPtr map[string]uintptr) {
	if t.Kind() == reflect.Invalid {
		panic("unexpected invalid kind during register type!")
	}

	name := constants.TypePrefix + resolveTypeName(t)
	if _, ok := symPtr[name]; ok {
		return
	}
	symPtr[name] = uintptr(unsafe.Pointer(t))

	switch t.Kind() {
	case reflect.Ptr, reflect.Chan, reflect.Array, reflect.Slice:
		registerType(rtypeOf(t.Elem()), symPtr)
	case reflect.Func:
		for i := 0; i < t.NumIn(); i++ {
			registerType(rtypeOf(t.In(i)), symPtr)
		}
		for i := 0; i < t.NumOut(); i++ {
			registerType(rtypeOf(t.Out(i)), symPtr)
		}
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			registerType(rtypeOf(t.Field(i).Type), symPtr)
		}
	case reflect.Map:
		registerType(rtypeOf(t.Key()), symPtr)
		registerType(rtypeOf(t.Elem()), symPtr)
	case reflect.Bool,
		reflect.Int, reflect.Uint,
		reflect.Int64, reflect.Uint64,
		reflect.Int32, reflect.Uint32,
		reflect.Int16, reflect.Uint16,
		reflect.Int8, reflect.Uint8,
		reflect.Float64, reflect.Float32,
		reflect.Complex64, reflect.Complex128,
		reflect.String, reflect.UnsafePointer,
		reflect.Uintptr,
		reflect.Interface:
		// Nothing to do
	default:
		panic(fmt.Sprintf("registerType found unexpected type (kind %s): ", t.Kind()))
	}
}

func RegSymbol(symPtr map[string]uintptr) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		// hotgraft: the running image itself, even if the file at its path
		// was replaced or deleted since the program started.
		path = "/proc/self/exe"
	}
	// hotgraft: stop on a failed read. addLinkName panics when runtime symbols
	// are missing (a binary built with -ldflags=-s), which would kill the host.
	if err = regSymbol(symPtr, path, false); err != nil {
		return err
	}
	if err = addLinkNameChecked(symPtr); err != nil {
		return err
	}
	registerHostTypes(symPtr) // hotgraft: upstream registers names made by reflect
	return nil
}

func regSymbol(symPtr map[string]uintptr, path string, isIgnoreItab bool) error {
	symbols, err := hostSymbols(path)
	if err != nil {
		return err
	}
	for _, sym := range symbols {
		if sym.Name == constants.OsStdout {
			symPtr[sym.Name] = uintptr(sym.Addr)
		}
	}
	//Address space layout randomization(ASLR)
	//golang 1.15 symbol address has offset, before 1.15 offset is 0
	addrOff := int64(uintptr(unsafe.Pointer(&os.Stdout))) - int64(symPtr[constants.OsStdout])
	hostFile.slide = addrOff
	for _, sym := range symbols {
		code := strings.ToUpper(string(sym.Code))
		if code == "B" || code == "D" || code == "T" || code == "R" {
			// hotgraft: keep the host's main.* symbols. Upstream skips them because it
			// loads a new main package; hotgraft patches the host's own main package
			// and must share its globals.
			if !isTypeName(sym.Name) {
				if !(isItabName(sym.Name) && isIgnoreItab) {
					symPtr[sym.Name] = uintptr(int64(sym.Addr) + addrOff)
				}
				if strings.HasSuffix(sym.Name, constants.FunctionWrapperSuffix) {
					nName := strings.TrimSuffix(sym.Name, constants.FunctionWrapperSuffix)
					if _, ok := symPtr[nName]; !ok {
						symPtr[nName] = symPtr[sym.Name]
					}
				}
			}
		}
	}

	// hotgraft: the file is read when the first patch arrives, which may be
	// long after startup. Make sure it is still the image that is running: a
	// rebuilt binary at the same path would give every address wrongly.
	if err := checkRunningImage(symbols, addrOff); err != nil {
		return err
	}

	// if only abi symbols in runtime environment, set abi internal symbol same as abi0
	for symName, ptr := range symPtr {
		if strings.HasSuffix(symName, constants.ABI0_SUFFIX) {
			nName := strings.TrimSuffix(symName, constants.ABI0_SUFFIX)
			if _, ok := symPtr[nName]; !ok {
				symPtr[nName] = ptr
			}
		}
	}

	registerTypeAssertInterfaceSwitchCache(symPtr)
	return nil
}

// addLinkNameChecked is addLinkName, with its panic on a missing runtime
// symbol turned into an error (a hotgraft addition).
func addLinkNameChecked(symPtr map[string]uintptr) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v (was the program linked with -s, which drops the symbol table?)", r)
		}
	}()
	addLinkName(symPtr)
	return nil
}

// printed is what runtime.Func calls the function with this symbol name: it
// leaves out type arguments (a hotgraft addition).
func printed(name string) string {
	from, to := strings.IndexByte(name, '['), strings.LastIndexByte(name, ']')
	if from < 0 || to < from {
		return name
	}
	return name[:from] + "[...]" + name[to+1:]
}

// checkRunningImage compares a sample of the file's Go functions with what
// the runtime knows about the running image (a hotgraft addition). A rebuilt
// file disagrees on most of them; a few odd names may differ in any build.
func checkRunningImage(symbols []hostSym, addrOff int64) error {
	checked, wrong := 0, 0
	var example string
	for i, sym := range symbols {
		special := sym.Name == "main.main" || sym.Name == "runtime.main"
		if strings.ToUpper(string(sym.Code)) != "T" || (i%61 != 0 && !special) ||
			!strings.Contains(sym.Name, ".") || strings.HasPrefix(sym.Name, "_") {
			continue
		}
		addr := uintptr(int64(sym.Addr) + addrOff)
		f := runtime.FuncForPC(addr)
		if f == nil {
			continue // not a Go function (cgo, assembly without metadata)
		}
		checked++
		if name := printed(strings.TrimSuffix(sym.Name, constants.ABI0_SUFFIX)); f.Entry() != addr || f.Name() != name {
			wrong++
			if special {
				wrong += 1000
			}
			example = sym.Name
		}
	}
	if wrong >= 1000 || (wrong >= 3 && wrong*4 > checked) {
		return fmt.Errorf("the program file on disk is not the running program (rebuilt since it started?): %s is elsewhere in memory", example)
	}
	return nil
}

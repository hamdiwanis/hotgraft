package goloader

import (
	"io"
	"reflect"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/link"
	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
)

type Linker link.Linker
type CodeModule link.CodeModule

func ReadObj(file, pkgPath string) (*Linker, error) {
	linker, err := link.ReadObj(file, pkgPath)
	return (*Linker)(linker), err
}

func ReadObjs(files []string, pkgPaths []string) (*Linker, error) {
	linker, err := link.ReadObjs(files, pkgPaths)
	return (*Linker)(linker), err
}

func Load(linker *Linker, symPtr map[string]uintptr) (codeModule *CodeModule, err error) {
	module, err := link.Load((*link.Linker)(linker), symPtr)
	return (*CodeModule)(module), err
}

func (codeModule *CodeModule) Bases() (text, types uintptr) {
	return (*link.CodeModule)(codeModule).Bases()
}

func (codeModule *CodeModule) Unload() {
	(*link.CodeModule)(codeModule).Unload()
}

func UnresolvedSymbols(linker *Linker, symPtr map[string]uintptr) []string {
	return link.UnresolvedSymbols((*link.Linker)(linker), symPtr)
}

func ReadDependPackages(linker *Linker, files, pkgPaths []string, symbolNames []string, symPtr map[string]uintptr) error {
	return link.ReadDependPackages((*link.Linker)(linker), files, pkgPaths, symbolNames, symPtr)
}

func Mmap(size int) ([]byte, error) {
	return mmap.Mmap(size)
}

// ErrCodePoolFull reports that loaded code has used up the code pool.
var ErrCodePoolFull = mmap.ErrPoolFull

// CodePoolUsage returns the bytes of the code pool in use and its size.
func CodePoolUsage() (used, size uintptr) { return mmap.PoolUsage() }

func Munmap(b []byte) (err error) {
	return mmap.Munmap(b)
}

func Parse(file, pkgPath string) ([]string, error) {
	return link.Parse(file, pkgPath)
}

func RegSymbol(symPtr map[string]uintptr) error {
	return link.RegSymbol(symPtr)
}

// HostCode is a hotgraft addition; see link.HostCode.
func HostCode(addr uintptr, n int) []byte { return link.HostCode(addr, n) }

func RegSymbolWithPath(symPtr map[string]uintptr, path string) error {
	return link.RegSymbolWithPath(symPtr, path)
}

func RegTypes(symPtr map[string]uintptr, interfaces ...interface{}) {
	link.RegTypes(symPtr, interfaces)
}

func Serialize(linker *Linker, writer io.Writer) error {
	return link.Serialize((*link.Linker)(linker), writer)
}

func UnSerialize(reader io.Reader) (*Linker, error) {
	linker, err := link.UnSerialize(reader)
	return (*Linker)(linker), err
}

// ReadObjFuncs is a hotgraft addition; see link.ReadObjFuncs.
func ReadObjFuncs(file, pkgPath string, funcs []string, symPtr map[string]uintptr, extra [][2]string, inited map[string]bool, imports []string, runInit bool, made Made) (*Linker, []string, error) {
	linker, needInit, err := link.ReadObjFuncs(file, pkgPath, funcs, symPtr, extra, inited, imports, runInit, made)
	return (*Linker)(linker), needInit, err
}

// Made is a hotgraft addition; see link.Made.
type Made = link.Made

// MethodNames is a hotgraft addition; see link.MethodNames.
func MethodNames(typ uintptr) []string { return link.MethodNames(typ) }

// HostUses is a hotgraft addition; see link.Linker.HostUses.
func HostUses(linker *Linker, pkgs, made []string) []string {
	return (*link.Linker)(linker).HostUses(pkgs, made)
}

// InitUses is a hotgraft addition; see link.Linker.InitUses.
func InitUses(linker *Linker, pkgs, funcs []string) (all []string, host map[string]bool) {
	return (*link.Linker)(linker).InitUses(pkgs, funcs)
}

// LeftOutMaps is a hotgraft addition; see link.LeftOutMaps.
type LeftOutMaps = link.LeftOutMaps

// RestartError is a hotgraft addition; see link.RestartError.
type RestartError = link.RestartError

// Defines is a hotgraft addition; see obj.Defines.
func Defines(file string, names map[string]bool) ([]string, error) { return obj.Defines(file, names) }

// TooFar is a hotgraft addition; see link.TooFar.
func TooFar(name string, distance int) *RestartError { return link.TooFar(name, distance) }

// HostType is a hotgraft addition; see link.HostType.
func HostType(name string) uintptr { return link.HostType(name) }

// PathToPrefix is the symbol-name prefix of a package path: the compiler
// escapes some characters, such as a dot in the last element ("yaml%2ev3").
// A hotgraft addition.
func PathToPrefix(pkgPath string) string { return obj.PathToPrefix(pkgPath) }

// ValueOf is a hotgraft addition; see link.ValueOf.
func ValueOf(name string) string { return link.ValueOf(name) }

// HostTypes is a hotgraft addition; see link.HostTypes.
func HostTypes(symPtr map[string]uintptr) func(name string) uintptr { return link.HostTypes(symPtr) }

// HostData is a hotgraft addition; see link.HostData.
func HostData(symPtr map[string]uintptr) ([][2]uintptr, error) { return link.HostData(symPtr) }

// Data is a hotgraft addition; see link.CodeModule.Data.
func (codeModule *CodeModule) Data() (start, end uintptr) {
	return (*link.CodeModule)(codeModule).Data()
}

// UnprotectData is a hotgraft addition; see link.UnprotectData.
func UnprotectData(host [][2]uintptr, addr, size uintptr) (restore func() error, err error) {
	return link.UnprotectData(host, addr, size)
}

// LayoutOf, Layout, OwnTypes, NewLayout, UnprotectTypes, EachHostType, TypeName, GenericOf, HideTypes, InitedBefore,
// ModuleData and TypeLists are hotgraft additions; see link/layout.go.
func LayoutOf(name string) string { return link.LayoutOf(name) }

func (codeModule *CodeModule) Layout(name string) uintptr {
	return (*link.CodeModule)(codeModule).Layout(name)
}

// MethodOf and Method are hotgraft additions; see link/lookup.go.
func MethodOf(typ, name string) string { return link.MethodOf(typ, name) }

func (codeModule *CodeModule) Method(typ, name string) (reflect.Type, uintptr, bool) {
	return (*link.CodeModule)(codeModule).Method(typ, name)
}

func OwnTypes() []reflect.Type { return append(link.OwnTypes(), reflect.TypeFor[CodeModule]()) }

func NewLayout(old, new uintptr) ([]uintptr, bool) { return link.NewLayout(old, new) }

func UnprotectTypes(at []uintptr) (func() error, error) { return link.UnprotectTypes(at) }

func HideTypes(typs []uintptr) (undo func()) { return link.HideTypes(typs) }

func GenericOf(typ uintptr) string { return link.GenericOf(typ) }

func EachHostType(f func(typ uintptr)) { link.EachHostType(f) }

func TypeName(typ uintptr) string { return link.TypeName(typ) }

func InitedBefore(symPtr map[string]uintptr, pkg string) ([]string, bool) {
	return link.InitedBefore(symPtr, pkg)
}

func ModuleData() [][2]uintptr { return link.ModuleData() }

func HostModule(md unsafe.Pointer) { link.HostModule(md) }

func AfterInit(f func()) bool { return link.AfterInit(f) }

func ModulePointers() [][3]uintptr { return link.ModulePointers() }

func Variables(mods []*CodeModule) [][2]uintptr {
	var ms []*link.CodeModule
	for _, m := range mods {
		ms = append(ms, (*link.CodeModule)(m))
	}
	return link.Variables(ms)
}

func TypeLists(symPtr map[string]uintptr) [][2]uintptr { return link.TypeLists(symPtr) }

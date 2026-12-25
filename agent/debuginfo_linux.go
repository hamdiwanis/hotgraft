package agent

import (
	"encoding/binary"
	"os"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// debugInfo is the file with the debug information of the program's own
// packages. hgo run -debug sets it with the linker flag -X; it is empty
// otherwise, and nothing here does anything.
var debugInfo string

// A debugger learns which files a program loaded, other than its own, from a
// list that the dynamic linker keeps in the program's memory: the section
// .dynamic has the address of an r_debug, which has that of the list. These
// are the same for a list of files that have nothing but debug information.
// hgo makes debugDynamic the program's section .dynamic. The dynamic linker's
// own list, if there is one, comes after the files.
var (
	debugDynamic [4]uint64
	debugList    rDebug
	debugFiles   *linkMap // the last of them in the list
	debugLibs    *linkMap // the dynamic linker's list
	debugSlide   uint64   // where the program is, relative to the addresses in its file
)

// rDebug is struct r_debug of <link.h>, and linkMap struct link_map.
type rDebug struct {
	version int32
	first   atomic.Pointer[linkMap]
	brk     uintptr
	state   int32
	base    uintptr
}

type linkMap struct {
	addr uint64
	name *byte
	dyn  uintptr
	next atomic.Pointer[linkMap]
	prev *linkMap
}

func init() {
	if debugInfo != "" {
		debugSlide, debugLibs = dynamicLinker()
		showFiles([]string{debugInfo}, true)
		debugDynamic[1] = uint64(uintptr(unsafe.Pointer(&debugList)))
		atomic.StoreUint64(&debugDynamic[0], dtDebug)
	}
}

// showFiles puts files on the list, instead of those there or after them. A
// debugger can stop the program and read the list at any time: each version
// of it becomes visible with one store.
func showFiles(files []string, replace bool) {
	if len(files) == 0 && !replace {
		return
	}
	head := new(linkMap)
	last := head
	for _, f := range files {
		m := &linkMap{addr: debugSlide, name: unsafe.StringData(f + "\x00")}
		last.next.Store(m)
		last = m
	}
	last.next.Store(debugLibs)
	if replace {
		// Debuggers take the first entry for the program itself.
		head.name = new(byte)
		debugList.version = 1
		debugList.first.Store(head)
	} else {
		debugFiles.next.Store(head.next.Load())
	}
	debugFiles = last
}

// show answers a request with a View.
func show(v *proto.View) proto.Response {
	if debugInfo == "" {
		return proto.Response{Error: "the program was not started by hgo run -debug"}
	}
	if v.Replace && traced() {
		return proto.Response{Debugged: true}
	}
	showFiles(v.Files, v.Replace)
	// One that attached in between may have seen either list.
	return proto.Response{OK: true, Debugged: v.Replace && traced()}
}

// traced reports whether a debugger is attached to this process.
func traced() bool {
	status, err := os.ReadFile("/proc/self/status")
	_, tracer, ok := strings.Cut(string(status), "\nTracerPid:\t")
	return err != nil || !ok || !strings.HasPrefix(tracer, "0\n")
}

// whereabouts returns where the symbols of a patch are. left are the functions
// with breakpoints in the code it replaced. If it was not applied, nothing
// runs its functions, but later patches use its types.
func whereabouts(mod *goloader.CodeModule, jumps []trampoline.Jump, left []string, applied bool) *proto.Loaded {
	addrs := func(m map[string]uintptr) map[string]uint64 {
		out := make(map[string]uint64, len(m))
		for name, addr := range m {
			out[name] = uint64(addr)
		}
		return out
	}
	text, types := mod.Bases()
	l := &proto.Loaded{List: uint64(uintptr(unsafe.Pointer(&debugDynamic))), Text: uint64(text), Types: uint64(types),
		TypeAddrs: addrs(mod.Types)}
	if !applied {
		return l
	}
	l.Funcs, l.Globals, l.Breakpoints = addrs(mod.Syms), addrs(mod.Globals), left
	for _, j := range jumps {
		l.Jumps = append(l.Jumps, [2]uint64{uint64(j.From), uint64(j.To)})
	}
	return l
}

const dtDebug = 21 // DT_DEBUG

// dynamicLinker returns how far the program is from the addresses in its file,
// and the dynamic linker's list, or nil for a static program.
func dynamicLinker() (slide uint64, libs *linkMap) {
	const (
		atPhdr, atPhnum     = 3, 5
		ptDynamic, ptPhdr   = 2, 6
		programHeaderLength = 56
	)
	auxv, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return 0, nil
	}
	var phdr, phnum uint64
	for ; len(auxv) >= 16; auxv = auxv[16:] {
		switch v := binary.LittleEndian.Uint64(auxv[8:]); binary.LittleEndian.Uint64(auxv) {
		case atPhdr:
			phdr = v
		case atPhnum:
			phnum = v
		}
	}
	if phdr == 0 {
		return 0, nil
	}
	var dynamic uint64
	heads := unsafe.Slice((*byte)(ptr(phdr)), phnum*programHeaderLength)
	for ; len(heads) > 0; heads = heads[programHeaderLength:] {
		vaddr := binary.LittleEndian.Uint64(heads[16:])
		switch binary.LittleEndian.Uint32(heads) {
		case ptPhdr:
			slide = phdr - vaddr
		case ptDynamic:
			dynamic = vaddr
		}
	}
	if dynamic == 0 {
		return slide, nil
	}
	for e := (*[2]uint64)(ptr(slide + dynamic)); e[0] != 0; e = (*[2]uint64)(unsafe.Add(unsafe.Pointer(e), 16)) {
		if e[0] == dtDebug && e[1] != 0 {
			return slide, (*rDebug)(ptr(e[1])).first.Load()
		}
	}
	return slide, nil
}

// ptr makes a pointer of an address outside of Go's memory.
func ptr(addr uint64) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

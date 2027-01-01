package link

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"fmt"
	"os"
	"slices"
	"strings"
)

// hotgraft: the host binary's symbol table, read with the standard library.
// Upstream used cmd/internal/objfile, which drags in most of the toolchain;
// goloader only needs each symbol's name, address and section class, with
// the same classes objfile (and go tool nm) report: T text, R read-only
// data, D data, B bss, U undefined.

type hostSym struct {
	Name string
	Addr uint64
	Code byte
}

func hostSymbols(path string) ([]hostSym, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hostFile.info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	hostFile.path, hostFile.code = path, nil
	if ef, err := elf.NewFile(f); err == nil {
		for _, p := range ef.Progs {
			if p.Type == elf.PT_LOAD && p.Flags&elf.PF_X != 0 {
				hostFile.code = append(hostFile.code, codeRange{p.Vaddr, p.Filesz, p.Off})
			}
		}
		return elfSymbols(ef)
	}
	if mf, err := macho.NewFile(f); err == nil {
		if t := mf.Segment("__TEXT"); t != nil {
			hostFile.code = append(hostFile.code, codeRange{t.Addr, t.Filesz, t.Offset})
		}
		return machoSymbols(mf), nil
	}
	if pf, err := pe.NewFile(f); err == nil {
		for _, s := range pf.Sections {
			if s.Characteristics&pe.IMAGE_SCN_MEM_EXECUTE != 0 {
				hostFile.code = append(hostFile.code, codeRange{peBase(pf) + uint64(s.VirtualAddress), uint64(min(s.Size, s.VirtualSize)), uint64(s.Offset)})
			}
		}
		return peSymbols(pf), nil
	}
	return nil, fmt.Errorf("%s: not an ELF, Mach-O or PE executable", path)
}

// hostFile is where the program's code is in its file, as hostSymbols and
// regSymbol found it.
var hostFile struct {
	path  string
	info  os.FileInfo
	code  []codeRange
	slide int64 // what to add to an address in the file (ASLR)
}

type codeRange struct{ addr, size, off uint64 }

// HostCode returns the n bytes of the program's code at addr as they are in
// its file, whatever a debugger changed in memory. It returns nil if they are
// not in there, or if the file is not the one RegSymbol read any more.
func HostCode(addr uintptr, n int) []byte {
	at, size := uint64(int64(addr)-hostFile.slide), uint64(n)
	for _, r := range hostFile.code {
		if at < r.addr || at+size > r.addr+r.size {
			continue
		}
		f, err := os.Open(hostFile.path)
		if err != nil {
			return nil
		}
		defer f.Close()
		was := hostFile.info
		if fi, err := f.Stat(); err != nil || !os.SameFile(fi, was) || fi.Size() != was.Size() || !fi.ModTime().Equal(was.ModTime()) {
			return nil
		}
		b := make([]byte, n)
		if _, err := f.ReadAt(b, int64(r.off+at-r.addr)); err != nil {
			return nil
		}
		return b
	}
	return nil
}

func elfSymbols(f *elf.File) ([]hostSym, error) {
	syms, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	out := make([]hostSym, 0, len(syms))
	for _, s := range syms {
		code := byte('?')
		switch {
		case s.Section == elf.SHN_UNDEF:
			code = 'U'
		case s.Section == elf.SHN_COMMON:
			code = 'B'
		case int(s.Section) < len(f.Sections):
			switch f.Sections[s.Section].Flags & (elf.SHF_WRITE | elf.SHF_ALLOC | elf.SHF_EXECINSTR) {
			case elf.SHF_ALLOC | elf.SHF_EXECINSTR:
				code = 'T'
			case elf.SHF_ALLOC:
				code = 'R'
			case elf.SHF_ALLOC | elf.SHF_WRITE:
				code = 'D'
			}
		}
		out = append(out, hostSym{Name: s.Name, Addr: s.Value, Code: code})
	}
	return withoutDoubles(out), nil
}

// withoutDoubles leaves out the second symbol of a function. In a program that
// imports package plugin, the linker writes local.F next to each function F.
// A package can be called local too: then there is no F at that address.
func withoutDoubles(syms []hostSym) []hostSym {
	const prefix = "local."
	double := map[string]uint64{}
	for _, s := range syms {
		if name, ok := strings.CutPrefix(s.Name, prefix); ok && s.Code == 'T' {
			double[name] = s.Addr
		}
	}
	if len(double) == 0 {
		return syms
	}
	found := map[string]bool{}
	for _, s := range syms {
		if addr, ok := double[s.Name]; ok && addr == s.Addr {
			found[prefix+s.Name] = true
		}
	}
	return slices.DeleteFunc(syms, func(s hostSym) bool { return found[s.Name] })
}

func machoSymbols(f *macho.File) []hostSym {
	if f.Symtab == nil {
		return nil
	}
	const stabTypeMask = 0xe0
	out := make([]hostSym, 0, len(f.Symtab.Syms))
	for _, s := range f.Symtab.Syms {
		if s.Type&stabTypeMask != 0 {
			continue // debugger entry
		}
		code := byte('?')
		if s.Sect == 0 {
			code = 'U'
		} else if int(s.Sect) <= len(f.Sections) {
			sect := f.Sections[s.Sect-1]
			switch sect.Seg {
			case "__TEXT", "__DATA_CONST":
				code = 'R'
			case "__DATA":
				code = 'D'
			}
			switch sect.Seg + " " + sect.Name {
			case "__TEXT __text":
				code = 'T'
			case "__DATA __bss", "__DATA __noptrbss":
				code = 'B'
			}
		}
		out = append(out, hostSym{Name: s.Name, Addr: s.Value, Code: code})
	}
	return out
}

// peSymbols reads a Windows executable's COFF symbol table. A symbol's Value
// is its offset in its section, so its address is the image base plus the
// section's virtual address plus Value (before ASLR, which regSymbol adjusts
// for).
func peSymbols(f *pe.File) []hostSym {
	base := peBase(f)
	const (
		cntCode   = 0x00000020 // IMAGE_SCN_CNT_CODE
		cntUninit = 0x00000080 // IMAGE_SCN_CNT_UNINITIALIZED_DATA
		memWrite  = 0x80000000 // IMAGE_SCN_MEM_WRITE
	)
	out := make([]hostSym, 0, len(f.Symbols))
	for _, s := range f.Symbols {
		if s.SectionNumber <= 0 || int(s.SectionNumber) > len(f.Sections) {
			if s.SectionNumber == 0 {
				out = append(out, hostSym{Name: s.Name, Code: 'U'})
			}
			continue
		}
		sect := f.Sections[s.SectionNumber-1]
		code := byte('R')
		switch c := sect.Characteristics; {
		case c&cntCode != 0:
			code = 'T'
		case c&cntUninit != 0:
			code = 'B'
		case c&memWrite != 0:
			code = 'D'
		}
		out = append(out, hostSym{Name: s.Name, Addr: base + uint64(sect.VirtualAddress) + uint64(s.Value), Code: code})
	}
	return out
}

func peBase(f *pe.File) uint64 {
	switch h := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		return h.ImageBase
	case *pe.OptionalHeader32:
		return uint64(h.ImageBase)
	}
	return 0
}

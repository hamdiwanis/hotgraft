package link

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"fmt"
	"os"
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
	if ef, err := elf.NewFile(f); err == nil {
		return elfSymbols(ef)
	}
	if mf, err := macho.NewFile(f); err == nil {
		return machoSymbols(mf), nil
	}
	if pf, err := pe.NewFile(f); err == nil {
		return peSymbols(pf), nil
	}
	return nil, fmt.Errorf("%s: not an ELF, Mach-O or PE executable", path)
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
	return out, nil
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
	var base uint64
	switch h := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		base = h.ImageBase
	case *pe.OptionalHeader32:
		base = uint64(h.ImageBase)
	}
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

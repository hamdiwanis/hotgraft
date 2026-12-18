//go:build 386 || amd64
// +build 386 amd64

package obj

import (
	"fmt"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/sys"
	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// hotgraft: upstream copied x86asm's types and found x86asm.decode1 in the
// host binary by symbol name, which needed the toolchain's disassembler linked
// in. ../x86asm, copied from golang.org/x/arch, does the same decoding.
type (
	Op   = x86asm.Op
	Inst = x86asm.Inst
)

// Decode decodes one instruction in 32- or 64-bit mode.
func Decode(src []byte, mode int) (Inst, error) { return x86asm.Decode(src, mode) }

// AddInstLinkName is kept for upstream callers; nothing needs resolving now.
func AddInstLinkName(symPtr map[string]uintptr) {}

func MarkReloc(text []byte, relocs []Reloc, offset int, archName string) {
	pc := 0
	relocId := 0
	arch := 32
	if archName == sys.ArchAMD64.Name {
		arch = 64
	}
	relocsLen := len(relocs)
	if relocsLen == 0 {
		return
	}
	textLen := len(text)
	for textLen != pc && relocId < relocsLen {
		inst, err := Decode(text[pc:], arch)
		if err != nil || inst.Len == 0 || inst.Op == 0 {
			pc = pc + 1
		} else {
			for relocId < relocsLen && relocs[relocId].Offset >= pc && relocs[relocId].Offset < pc+inst.Len {
				relocs[relocId].Op = uint(inst.Op)
				relocs[relocId].Text = text[pc : pc+inst.Len]
				relocs[relocId].Start = pc + offset
				relocs[relocId].End = pc + offset + inst.Len
				for _, arg := range inst.Args {
					if arg != nil {
						relocs[relocId].Args = append(relocs[relocId].Args, arg.String())
					}
				}
				relocId++
			}
			pc = pc + inst.Len
		}
	}
}

func GetOpName(op uint) string {
	return Op(op).String()
}

func DumpCode(text []byte, archName string) {
	pc := 0
	textLen := len(text)
	arch := 32
	if archName == sys.ArchAMD64.Name {
		arch = 64
	}
	for textLen != pc {
		inst, err := Decode(text[pc:], arch)
		if err != nil {
			fmt.Println("x86asm.Decode failed")
		}
		fmt.Println(inst)
		pc = pc + inst.Len
	}
}

func IsExtraRegister(regName string) bool {
	switch regName {
	case "R8", "R9", "R10", "R11", "R12", "R13", "R14", "R15":
		return true
	default:
		return false
	}
}

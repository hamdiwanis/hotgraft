package obj

import (
	"encoding/binary"
	"errors"
	"os"
	"runtime"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/archive"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// Lines are the source lines of a function's code: a hotgraft addition.
type Lines struct {
	File  string // of the function, as the compiler names it
	Start int    // the line that it begins on
	table []byte
}

// ReadLines reads them for the function name from a compiled package. It
// returns nil if there is no such function.
func ReadLines(file, name string) (*Lines, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	a, err := archive.Parse(f, false)
	if err != nil {
		return nil, err
	}
	for _, e := range a.Entries {
		if e.Type != archive.EntryGoObj {
			continue
		}
		data := make([]byte, e.Obj.Size)
		if _, err := f.ReadAt(data, e.Obj.Offset); err != nil {
			return nil, err
		}
		r := goobj.NewReaderFromBytes(data, false)
		if r == nil {
			return nil, errors.New("unknown object format")
		}
		for i := range uint32(r.NSym() + r.NHashed64def() + r.NHasheddef() + r.NNonpkgdef()) {
			if r.Sym(i).Name(r) != name {
				continue
			}
			l := &Lines{}
			for _, aux := range r.Auxs(i) {
				switch aux.Type() {
				case goobj.AuxFuncInfo:
					info, f := goobj.FuncInfo{}, FuncInfo{}
					readFuncInfo(&info, r.Data(symRef2Index(aux.Sym(), r)), &f)
					l.Start = int(f.StartLine)
					if len(info.File) > 0 {
						l.File = r.File(int(info.File[0]))
					}
				case goobj.AuxPcline:
					l.table = r.Data(symRef2Index(aux.Sym(), r))
				}
			}
			if l.File != "" {
				return l, nil
			}
		}
	}
	return nil, nil
}

// At returns the line of the instruction at an offset in the function, 0 if it
// has none. The table is one of runtime.pcvalue.
func (l *Lines) At(offset int) int {
	quantum := 4
	if runtime.GOARCH == "amd64" {
		quantum = 1
	}
	line, pc := -1, 0
	for b := l.table; ; {
		change, n := binary.Uvarint(b)
		if n <= 0 || change == 0 && pc > 0 {
			return 0
		}
		length, m := binary.Uvarint(b[n:])
		if m <= 0 {
			return 0
		}
		b = b[n+m:]
		if change&1 != 0 {
			line += int(^(change >> 1))
		} else {
			line += int(change >> 1)
		}
		if pc += int(length) * quantum; offset < pc {
			return line
		}
	}
}

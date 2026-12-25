package obj

import (
	"os"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/archive"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// Defines returns those of names that the compiled package in file defines
// under a name that is not one of its own, as with go:linkname: runtime has
// "syscall.runtime_BeforeFork". A hotgraft addition.
func Defines(file string, names map[string]bool) (found []string, err error) {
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
		b := make([]byte, e.Obj.Size)
		if _, err := f.ReadAt(b, e.Obj.Offset); err != nil {
			return nil, err
		}
		r := goobj.NewReaderFromBytes(b, false)
		first := r.NSym() + r.NHashed64def() + r.NHasheddef()
		for i := first; i < first+r.NNonpkgdef(); i++ {
			if name := r.Sym(uint32(i)).Name(r); names[name] {
				found = append(found, name)
			}
		}
	}
	return found, nil
}

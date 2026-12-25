package obj

import (
	"strconv"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// hgo can be built with another Go version than the programs it patches. What
// it goes by in their objects has had the same number in every version. If a
// new version fails here, hgo has to pick its tables by the program's version.
func TestSameInAllVersions(t *testing.T) {
	for name, got := range map[string][2]int{
		"R_USENAMEDMETHOD": {reloctype.R_USENAMEDMETHOD, 25},
		"STEXT":            {symkind.STEXT, 1},
	} {
		if got[0] != got[1] {
			t.Errorf("%s is %d, and %d in the versions before", name, got[0], got[1])
		}
	}
}

// A newer Go has more builtins than this one's list.
func TestUnknownBuiltin(t *testing.T) {
	last := goobj.NBuiltin() - 1
	name, _ := goobj.BuiltinName(last)
	for i, want := range map[int]string{last: name, last + 1: "builtin#" + strconv.Itoa(last+1)} {
		if got := builtinName(i); got != want {
			t.Errorf("builtin %d of %d is %q, want %q", i, last+1, got, want)
		}
	}
}

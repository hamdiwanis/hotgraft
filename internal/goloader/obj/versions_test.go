package obj

import (
	"runtime"
	"slices"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// hgo can be built with another Go version than the programs it patches. The
// kinds of symbols have had the same number in every version. If a new version
// fails here, hgo has to pick them by the program's version, as it does with
// what numbers has.
func TestSameInAllVersions(t *testing.T) {
	for name, got := range map[string][2]int{
		"STEXT":      {symkind.STEXT, 1},
		"SRODATA":    {symkind.SRODATA, 3},
		"SNOPTRDATA": {symkind.SNOPTRDATA, 5},
		"SDATA":      {symkind.SDATA, 7},
		"SBSS":       {symkind.SBSS, 9},
		"SNOPTRBSS":  {symkind.SNOPTRBSS, 10},
	} {
		if got[0] != got[1] {
			t.Errorf("%s is %d, and %d in the versions before", name, got[0], got[1])
		}
	}
}

// The lists of all versions have what the tables of this one have.
func TestNumbersHere(t *testing.T) {
	n := numbersOf([]byte("go object linux amd64 " + runtime.Version() + " GOAMD64=v1\n"))
	if len(n.builtins) != goobj.NBuiltin() {
		t.Fatalf("%d builtins, want %d", len(n.builtins), goobj.NBuiltin())
	}
	for i := range goobj.NBuiltin() {
		if want, _ := goobj.BuiltinName(i); n.builtin(i) != want {
			t.Errorf("builtin %d is %q, want %q", i, n.builtin(i), want)
		}
	}
	if len(n.relocs) != len(relocTypes()) || len(n.relocs) < 90 {
		t.Errorf("%d relocation types, want %d", len(n.relocs), len(relocTypes()))
	}
	for i := range len(n.relocs) + 1 {
		if got := n.reloc(i); got != i {
			t.Errorf("%v is %d, want %d", objabi.RelocType(i), got, i)
		}
	}
	if got := n.reloc(reloctype.R_WEAKADDR); got != reloctype.R_WEAKADDR {
		t.Errorf("R_WEAKADDR is %d, want %d", got, reloctype.R_WEAKADDR)
	}
}

func TestNumbersOf(t *testing.T) {
	for header, want := range map[string]struct{ float64, initorder, jmploong64 int }{
		"go object linux amd64 go1.25.14 GOAMD64=v1\n":                {247, 95, 88},
		"go object darwin arm64 go1.26 X:nodwarf5\n":                  {248, 99, 92},
		"go object linux amd64 go1.27.5\n":                            {281, 102, 0},
		"go object linux amd64 devel go1.28-0a1b2c3 Mon Jan 1 2027\n": {284, 102, 0},
	} {
		n := numbersOf([]byte(header))
		if got := n.builtin(want.float64); got != "type:float64" {
			t.Errorf("%q: builtin %d is %s, want type:float64", header, want.float64, got)
		}
		if got := n.reloc(want.initorder); got != reloctype.R_INITORDER {
			t.Errorf("%q: relocation %d is %d, want R_INITORDER, %d", header, want.initorder, got, reloctype.R_INITORDER)
		}
		// Go 1.27 doesn't have it.
		if _, ok := relocTypes()["R_JMPLOONG64"]; want.jmploong64 != 0 && !ok && n.reloc(want.jmploong64) != noReloc+want.jmploong64 {
			t.Errorf("%q: relocation %d, R_JMPLOONG64, is taken for %v", header, want.jmploong64, objabi.RelocType(n.reloc(want.jmploong64)))
		}
		// Two that become one could hide a change.
		if s := slices.Sorted(slices.Values(n.relocs)); len(slices.Compact(s)) != len(n.relocs) {
			t.Errorf("%q: relocation types that become the same", header)
		}
	}
	// A release that there are no tables for.
	n := numbersOf([]byte("go object linux amd64 go1.99\n"))
	if b, r := n.builtin(300), n.reloc(30); b != "builtin#300" || r != 30 {
		t.Errorf("got %q and %d", b, r)
	}
}

package obj

import (
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// numbers is what some of the numbers in an object mean, which differs between
// Go releases: a hotgraft addition. hgo can be built with another release than
// the programs it patches. In the program itself they are the same.
type numbers struct {
	builtins []string // functions and types that are referred to by number
	relocs   []int    // the number that each relocation type has here, less 1
}

var goRelease = regexp.MustCompile(`\bgo1\.\d+`)

// noReloc is added to the number of a relocation type that there isn't here, so
// that it is not taken for another.
const noReloc = 1000

// numbersOf returns the numbers of the object that begins with header.
func numbersOf(header []byte) numbers {
	release := string(goRelease.Find(header))
	n := numbers{builtins: goobj.BuiltinsOf(release)}
	for i, name := range objabi.RelocTypesOf(release) {
		t, ok := relocTypes()[name]
		if !ok {
			t = noReloc + i + 1
		}
		n.relocs = append(n.relocs, t)
	}
	return n
}

// relocTypes has the relocation types of the release this is built with.
var relocTypes = sync.OnceValue(func() map[string]int {
	types := map[string]int{}
	for i := 1; ; i++ {
		name := objabi.RelocType(i).String()
		if strings.HasPrefix(name, "RelocType(") {
			return types
		}
		types[name] = i
	}
})

// builtin returns the name of what an object refers to by number. If the
// release is not known, it is only good to compare it with others.
func (n numbers) builtin(i int) string {
	if i < len(n.builtins) {
		return n.builtins[i]
	}
	return "builtin#" + strconv.Itoa(i)
}

// reloc returns a relocation type as it is here. The weak ones, which are
// negative, are the same in all releases.
func (n numbers) reloc(t int) int {
	if 0 < t && t <= len(n.relocs) {
		return n.relocs[t-1]
	}
	return t
}

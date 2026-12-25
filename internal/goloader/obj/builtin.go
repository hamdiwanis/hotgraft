package obj

import (
	"strconv"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// builtinName names a reference to a function that the compiler calls by
// number: a hotgraft addition. hgo may read what another Go version compiled,
// whose list is another. It only compares two such objects with each other, so
// any name does. In the program itself the versions are the same.
func builtinName(i int) string {
	if i < goobj.NBuiltin() {
		name, _ := goobj.BuiltinName(i)
		return name
	}
	return "builtin#" + strconv.Itoa(i)
}

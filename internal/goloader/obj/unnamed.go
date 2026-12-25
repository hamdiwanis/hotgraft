package obj

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
)

// This file is a hotgraft addition. A reference to a symbol of another package
// is a number. The object has a name for it too, but only if code or data
// refers to the symbol, not if it is just the type of a variable. Upstream
// takes such a variable for one without a type, hence without pointers, and
// the garbage collector frees what it points to. With the archive of the
// package the type can be resolved. Without it, it gets a name that says which
// archive that is: "type:net/url.?12@6f0c..." is type 12 of net/url, as that
// package was with this fingerprint.

// unnamedType returns that name for a reference (see encodeSymRef) that could
// not be resolved, "" if it is not one to another package.
func unnamedType(refname string, r *goobj.Reader) string {
	splits := strings.Split(refname, "#")
	if len(splits) != 3 {
		return constants.EmptyString
	}
	pkgidx, err := strconv.Atoi(splits[1])
	if err != nil || pkgidx <= goobj.PkgIdxInvalid || pkgidx >= r.NPkg() {
		return constants.EmptyString
	}
	pkg := r.Pkg(pkgidx)
	name := constants.TypePrefix + PathToPrefix(pkg) + unnamedMark + splits[2] + "@"
	for _, l := range r.Autolib() {
		if l.Pkg == pkg {
			name += fmt.Sprintf("%x", l.Fingerprint)
		}
	}
	return name
}

const unnamedMark = ".?"

// UnnamedType takes apart a type name that unnamedType made: pkg is the prefix
// of the names of its package's types ("type:net/url."), id the rest.
func UnnamedType(name string) (pkg, id string, ok bool) {
	i := strings.LastIndex(name, unnamedMark)
	if i < 0 || strings.Trim(name[i+len(unnamedMark):], "0123456789abcdef@") != "" {
		return "", "", false
	}
	return name[:i+1], name[i+len(unnamedMark):], true
}

//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// TestLeftOutMap makes a patch the first to use large maps, one of the
// program's own and those in package unicode that regexp needs. The linker
// leaves such maps out of a normal build.
func TestLeftOutMap(t *testing.T) {
	var entries strings.Builder
	for i := range 40 {
		fmt.Fprintf(&entries, "\t%d: \"n%d\",\n", i, i)
	}
	prog := func(value string) map[string]string {
		return map[string]string{"main.go": serve("\t\"regexp\"\n\t\"unicode\"", value, "var names = map[int]string{\n"+entries.String()+"}\n\nvar (\n\t_ *regexp.Regexp\n\t_ = unicode.IsUpper\n)\n")}
	}
	s := startOne(t, prog(`"v1"`))
	step(t, s, "own map", prog(`names[7], len(names)`), Patched, "n7 40")
	step(t, s, "a map of the standard library", prog(`len(unicode.Scripts) > 100, regexp.MustCompile("\\p{Greek}+").FindString("abγδe")`), Patched, "true γδ")
}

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

// TestInitImports imports packages for what their init does: with _, or for a
// constant. No code in the patch refers to them.
func TestInitImports(t *testing.T) {
	const reg = "package reg\n\nvar Names []string\n\nfunc Add(s string) { Names = append(Names, s) }\n"
	plugin := func(name, more string) string {
		return "package " + name + "\n\nimport \"example.com/app/reg\"\n" + more + "\nfunc init() { reg.Add(\"" + name + "\") }\n"
	}
	prog := func(imports, value string) map[string]string {
		return map[string]string{"main.go": serve("\t\"example.com/app/reg\"\n"+imports, value, "")}
	}
	const a, b, c = "\t_ \"example.com/app/a\"\n", "\t_ \"example.com/app/b\"\n", "\t\"example.com/app/c\"\n"
	files := prog(a, "reg.Names")
	files["reg/reg.go"], files["a/a.go"] = reg, plugin("a", "")
	s := startOne(t, files)

	files = prog(a+b, "reg.Names")
	files["b/b.go"] = plugin("b", "")
	step(t, s, "import _ and nothing else", files, Patched, "[a b]")
	step(t, s, "no second init", prog(a+b, `"again", reg.Names`), Patched, "again [a b]")
	files = prog(a+b+c, "c.C, reg.Names")
	files["c/c.go"] = plugin("c", "\nconst C = \"c\"\n")
	step(t, s, "import for a constant", files, Patched, "c [a b c]")
	step(t, s, "standard library", prog(a+b+c+"\t\"image\"\n\t_ \"image/gif\"\n\t\"strings\"\n",
		`func() string { _, f, err := image.DecodeConfig(strings.NewReader("GIF89a\x01\x00\x01\x00\x00\x00\x00")); return fmt.Sprint(len(reg.Names), c.C, " ", f, err) }()`), Patched, "3c gif<nil>")
	step(t, s, "import _ removed", prog(b, "reg.Names"), Restart, "[b]")
}

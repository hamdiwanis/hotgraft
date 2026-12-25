//go:build e2e

package e2e

import (
	"fmt"
	"runtime"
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

// TestLeftOutVar makes a patch the first to use a variable. The linker has left
// it out. What it points to is another matter if init stores something in that.
func TestLeftOutVar(t *testing.T) {
	prog := func(value string) map[string]string {
		return map[string]string{"main.go": serve("", value, `type config struct{ port string }

func port() string { return "80" + "80" }

var (
	plain  = config{port()}
	static = &config{"80"}
	conf   = &config{port()}
	ports  = []string{"80", port()}
	nested = &struct{ all []*config }{[]*config{{"80"}, {port()}}}
)
`)}
	}
	s := startOne(t, prog(`"v1"`))
	step(t, s, "no pointer", prog(`plain.port`), Patched, "8080")
	step(t, s, "nothing computed", prog(`static.port`), Patched, "80")
	step(t, s, "a pointer", prog(`conf.port`), Restart, "8080")
	step(t, s, "used before", prog(`conf.port, "again"`), Patched, "8080 again")
	step(t, s, "a slice", prog(`conf.port, ports`), Restart, "8080 [80 8080]")
	step(t, s, "a pointer in it", prog(`conf.port, ports, nested.all[1].port`), Restart, "8080 [80 8080] 8080")
	if want := "uses a variable the program was linked without: main.nested"; !strings.Contains(s.Log(), want) {
		t.Errorf("hgo did not say %q", want)
	}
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

// TestMethodSets adds methods to a type that is in an interface already: the
// process has its method set, and code that looks for methods goes by that.
func TestMethodSets(t *testing.T) {
	prog := func(imports, value, decls string) map[string]string {
		return map[string]string{"main.go": serve(imports, value, "type T struct{ N int }\n\nvar p any = &T{3}\n\n"+decls)}
	}
	const (
		double = "func (t *T) Double() int { return 2 * t.N }\n"
		str    = "func (t *T) String() string { return \"T!\" }\n"
		total  = "func (t *T) Total() int { return 3 * t.N }\n"
		half   = "func (t *T) half() int { return t.N / 2 }\n"
	)
	s := startOne(t, prog("", "p", ""))
	step(t, s, "helper", prog("", "p, p.(*T).Double()", double), Patched, "&{3} 6")
	step(t, s, "interface with the helper of an earlier save", prog("", "is(p)",
		double+"func is(x any) bool { _, ok := x.(interface{ Double() int }); return ok }\n"), Restart, "true")
	step(t, s, "String and nothing else", prog("", "is(p)",
		double+str+"func is(x any) bool { _, ok := x.(interface{ Double() int }); return ok }\n"), Restart, "true")
	step(t, s, "String is found", prog("", "p", double+str), Patched, "T!")
	step(t, s, "helper removed", prog("", `p, "one less"`, str), Patched, "T! one less")
	step(t, s, "String removed", prog("", "p", ""), Restart, "&{3}")
	if want := "method set changed: *main.T no longer implements fmt.Stringer"; !strings.Contains(s.Log(), want) {
		t.Errorf("hgo did not say %q", want)
	}

	// A template finds methods by name.
	const imports = "\t\"strings\"\n\t\"text/template\""
	show := func(text string) string {
		return "func show() string {\n\tvar sb strings.Builder\n\terr := template.Must(template.New(\"\").Parse(\"" + text + "\")).Execute(&sb, p)\n\treturn fmt.Sprint(sb.String(), \" \", err)\n}\n"
	}
	s = startOne(t, prog(imports, "show()", show("{{.N}}")))
	step(t, s, "helper no template can use", prog(imports, "show(), p.(*T).half()", half+show("{{.N}}")), Patched, "3 <nil> 1")
	step(t, s, "method for a template", prog(imports, "show()", half+total+show("{{.Total}}")), Restart, "9 <nil>")
}

// TestFarPool has large variables between the program's code and the code pool:
// the linker sorts both by size. A branch reaches 2 GiB on amd64 and 128 MiB on
// arm64, where nothing in this program can be patched.
func TestFarPool(t *testing.T) {
	prog := func(value, sum string) map[string]string {
		return map[string]string{"main.go": serve("", value, `var a, b, c, d [40 << 20]byte

func init() { a[1], b[1], c[1], d[1] = 1, 2, 3, 4 }

// sum calls nothing: only the jump to its new version is too long.
func sum(p *[4]byte) (n int) {
	for i := range p {
		n += `+sum+`
	}
	return n
}
`)}
	}
	want := Patched
	if runtime.GOARCH == "arm64" {
		want = Restart
	}
	s := startOne(t, prog("sum(&[4]byte{a[1], b[1], c[1], d[1]})", "int(p[i])"))
	step(t, s, "a function that calls nothing", prog("sum(&[4]byte{a[1], b[1], c[1], d[1]})", "int(p[i]) * 2"), want, "20")
	step(t, s, "one that calls others", prog(`"sum", sum(&[4]byte{a[1], b[1], c[1], d[1]})`, "int(p[i]) * 2"), want, "sum 20")
	if n := strings.Count(s.Log(), "the program is too large to patch on arm64: "); want == Restart && n != 2 {
		t.Errorf("hgo gave the reason %d times, want 2", n)
	}
}

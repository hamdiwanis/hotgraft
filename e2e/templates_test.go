//go:build e2e

package e2e

import (
	goversion "go/version"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// templates is a program whose page is a template with this text, for what
// data returns.
func templates(text, decls string) string {
	return serve("\t\"strings\"\n\t\"html/template\"", "show()", "const text = "+strconv.Quote(text)+`

func show() string {
	var sb strings.Builder
	if err := template.Must(template.New("").Parse(text)).Execute(&sb, data()); err != nil {
		_, msg, _ := strings.Cut(err.Error(), ": ")
		return msg
	}
	return sb.String()
}

`+decls)
}

// TestTemplateMethods gives types methods that only templates use, changes them
// and takes them away.
func TestTemplateMethods(t *testing.T) {
	prog := func(text, cart, item string) map[string]string {
		src := templates(text, "var cart = &Cart{Item: store.Item{Name: \"pen\", Price: 3}, by: \"Ann\"}\n\nfunc data() any { return cart }\n\ntype Cart struct {\n\tstore.Item\n\tby string\n}\n\n"+cart)
		return map[string]string{
			"main.go":        strings.Replace(src, "import (", "import (\n\t\"example.com/app/store\"", 1),
			"store/store.go": "package store\n\ntype Item struct {\n\tName string\n\tPrice int\n}\n\n" + item,
		}
	}
	s := startOne(t, prog("{{.Name}}", "", ""))
	const (
		buyer = "func (c *Cart) Buyer() string { return c.by }\n"
		total = "func (i Item) Total(n int) int { return i.Price * n }\n"
	)
	step(t, s, "only the template asks for it", prog("{{.Name}} {{.Buyer}}", buyer, ""), Patched, "pen Ann")
	step(t, s, "its body", prog("{{.Name}} {{.Buyer}}", strings.Replace(buyer, "c.by", `"for " + c.by`, 1), ""), Patched, "pen for Ann")
	step(t, s, "promoted from another package", prog("{{.Buyer}} {{.Total 2}} {{.Item.Total 3}}", buyer, total), Patched, "Ann 6 9")
	step(t, s, "the body of that", prog("{{.Buyer}} {{.Total 2}} {{.Item.Total 3}}", buyer, strings.Replace(total, "* n", "* n + 1", 1)), Patched, "Ann 7 10")
	step(t, s, "another signature", prog("{{.Buyer}} {{.Total 2 `x`}}", buyer, "func (i Item) Total(n int, unit string, more ...int) (string, error) { return unit + i.Name, nil }\n"), Patched, "Ann xpen")
	step(t, s, "a method of its own", prog("{{.Buyer}} {{.Total}} {{.Item.Total 1 `y`}}", buyer+"func (c *Cart) Total() string { return \"all\" }\n", "func (i Item) Total(n int, unit string, more ...int) (string, error) { return unit + i.Name, nil }\n"), Patched, "Ann all ypen")
	step(t, s, "what returns a new type", prog("{{.Buyer.Initial}} {{range .Parts}}{{.Kind}};{{end}}",
		"type person string\n\nfunc (p person) Initial() string { return string(p[:1]) }\n\nfunc (c *Cart) Buyer() person { return person(c.by) }\n",
		"type Part struct{ n int }\n\nfunc (p *Part) Kind() int { return p.n }\n\nfunc (i *Item) Parts() []*Part { return []*Part{{1}, {2}} }\n"), Patched, "A 1;2;")
	step(t, s, "removed", prog("{{.Name}} {{.Parts}}", "", ""), Patched, ":1:12: executing \"\" at <.Parts>: can't evaluate field Parts in type *main.Cart")
	step(t, s, "back", prog("{{.Name}} {{.Buyer}}", buyer, total), Patched, "pen Ann")
	step(t, s, "String", prog("{{.Name}} {{.}}", buyer+"func (c *Cart) String() string { return \"cart\" }\n", total), Restart, "pen cart")
	because(t, s, "method set changed: *main.Cart now implements fmt.Stringer")
	step(t, s, "after a restart", prog("{{.Buyer}} {{.Total 2}}", buyer+"func (c *Cart) String() string { return \"cart\" }\n", total), Patched, "Ann 6")
	step(t, s, "one that the program started with", prog("{{.Buyer `to `}}", "func (c *Cart) Buyer(s string) string { return s + c.by }\nfunc (c *Cart) String() string { return \"cart\" }\n", total), Patched, "to Ann")
	step(t, s, "and that removed", prog("{{.Name}}", "func (c *Cart) String() string { return \"cart\" }\n", ""), Patched, "pen")
}

// TestTemplateRestarts has what the agent can't answer, or can't be sure of, in
// a program with a template.
func TestTemplateRestarts(t *testing.T) {
	const (
		item  = "type Item struct{ N int }\n\nvar item = &Item{3}\n\nfunc data() any { return item }\n\nfunc (i *Item) Old() int { return 1 }\n\n"
		total = "func (i *Item) Total() int { return i.N * 2 }\n"
	)
	version, err := exec.Command(goBin(), "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, decls   string
		before, after string // the template
		change        string // what is instead of Old's declaration
		page, why     string
	}{
		{"remembers the answer", `var has = map[string]bool{}

func init() { find(os.Args[0]); find("Tot" + "al"[:2]) }

// find is like a library that looks at each type once.
func find(name string) bool {
	if _, ok := has[name]; !ok {
		has[name] = reflect.ValueOf(item).MethodByName(name).IsValid()
	}
	return has[name]
}
`, "{{.N}}", "{{.Total}}", total, "6", "method set changed: *main.Item has a new method Total, and main looks up methods by name"},
		{"removed, and it goes through all", `func init() {
	for i := range reflect.TypeOf(item).NumMethod() {
		_ = reflect.TypeOf(item).Method(i)
	}
}
`, "{{.N}}", "{{.N}} {{.N}}", "", "3 3", "method set changed: *main.Item lost the method Old, and main looks up methods by name"},
		{"ranges over them", `func init() {
	for m := range reflect.ValueOf(item).Methods() {
		_ = os.Args[len(m.Name)-len(m.Name)]
	}
}
`, "{{.N}}", "{{.Total}}", total, "6", "method set changed: *main.Item has a new method Total, and main looks up methods by name"},
		{"ranges over those of a type", `func init() {
	for m := range reflect.TypeOf(item).Methods() {
		_ = os.Args[len(m.Name)-len(m.Name)]
	}
}
`, "{{.N}}", "{{.Total}}", total, "6", "method set changed: *main.Item has a new method Total, and main looks up methods by name"},
		{"a fixed name", `var has = len(os.Args) > 0 && reflect.ValueOf(item).MethodByName("Total").IsValid()
`, "{{.N}}", "{{.Total}}", total, "6", "method set changed: *main.Item has a new method Total, and code looks it up by name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if v, _, _ := strings.Cut(strings.TrimSpace(string(version)), "rc"); strings.Contains(tc.decls, ".Methods()") && goversion.Compare(v, "go1.26") < 0 {
				t.Skip("reflect has no such method yet")
			}
			const old = "func (i *Item) Old() int { return 1 }\n\n"
			prog := func(text, item string) map[string]string {
				src := templates(text, item+tc.decls)
				return map[string]string{"main.go": strings.Replace(src, "import (", "import (\n\t\"reflect\"", 1)}
			}
			s := startOne(t, prog(tc.before, item))
			next := item + tc.change
			if tc.change == "" {
				next = strings.Replace(item, old, "", 1)
			}
			step(t, s, "change", prog(tc.after, next), Restart, tc.page)
			because(t, s, tc.why)
		})
	}

	// Nothing could look for the method when it came, so the agent does not have it.
	t.Run("the first template comes later", func(t *testing.T) {
		prog := func(value, decls string) map[string]string {
			return map[string]string{"main.go": serve("", value+", data() != nil", item+decls)}
		}
		s := startOne(t, prog("item.N", ""))
		step(t, s, "a method", prog("item.Total()", total), Patched, "6 true")
		files := map[string]string{"main.go": templates("{{.Total}}", item+total)}
		step(t, s, "a template", files, Restart, "6")
		because(t, s, "method set changed: *main.Item has a new method Total, and text/template looks up methods by name")
	})

	// A template that has found a method is about to call it.
	t.Run("one is under way", func(t *testing.T) {
		const wait = "func (i *Item) Wait() string { select {} }\n\nfunc init() { go template.Must(template.New(\"\").Parse(\"{{.Wait}}\")).Execute(io.Discard, item) }\n"
		prog := func(text, item string) map[string]string {
			return map[string]string{"main.go": strings.Replace(templates(text, item+wait), "import (", "import (\n\t\"io\"", 1)}
		}
		s := startOne(t, prog("{{.Old}}", item))
		step(t, s, "a new method", prog("{{.Old}} {{.Total}}", item+total), Patched, "1 6")
		step(t, s, "another signature", prog("{{.Old 5}}", strings.Replace(item, "Old() int { return 1 }", "Old(n int) int { return n }", 1)), Restart, "5")
		because(t, s, "signature changed: main.(*Item).Old, called by template.(*state).evalField, which is still running")
	})
}

// TestTemplateInit adds a method in a save that also brings code to initialize,
// which runs before templates find the method.
func TestTemplateInit(t *testing.T) {
	prog := func(text, decls string) map[string]string {
		return map[string]string{"main.go": strings.Replace(templates(text, "type Item struct{ N int }\n\nfunc data() any { return Item{3} }\n\n"+decls), "import (", "import (\n\t\"errors\"", 1) + "\nvar errOne = errors.New(\"one\")\n"}
	}
	const (
		total = "func (i Item) Total() int { return i.N * 2 }\n\n"
		twice = "func (i Item) Twice() int { return i.N + i.N }\n\n"
		two   = "var errTwo = errors.New(\"two\")\n\n"
	)
	s := startOne(t, prog("{{.N}}", ""))
	step(t, s, "an error", prog("{{.Total}}", total+two), Patched, "6")
	step(t, s, "a template that runs at once", prog("{{.Twice}}", total+twice+two+"var page = show()\n"), Restart, "6")
	because(t, s, "method set changed: main.Item, and new code that has to be initialized before uses main.")

	// A save that only adds a method is a patch too, also after one that brought
	// a package.
	s = startOne(t, prog("{{.N}}", ""))
	csv := func(decls string) map[string]string {
		files := prog("{{.Total}}", decls)
		files["main.go"] = strings.NewReplacer("import (", "import (\n\t\"encoding/csv\"", "return Item{3}", "return Item{csv.NewReader(nil).FieldsPerRecord + 3}").Replace(files["main.go"])
		return files
	}
	step(t, s, "a package", csv(""), Patched, ":1:2: executing \"\" at <.Total>: can't evaluate field Total in type main.Item")
	step(t, s, "only a method", csv(total), Patched, "6")
}

// TestTemplateStructFields gives a type a field and a method for a template in
// one save: what the agent knows of the type's methods goes on to count after
// the type's fields changed.
func TestTemplateStructFields(t *testing.T) {
	prog := func(text, fields, values, methods string) map[string]string {
		return map[string]string{"main.go": templates(text, "type Row struct {\n"+fields+"}\n\n"+methods+"func data() any { return &Row{"+values+"} }\n")}
	}
	const (
		twice = "func (r *Row) Twice() int { return r.N * 2 }\n\n"
		full  = "func (r Row) Full() string { return r.First + \"/\" + r.Last }\n\n"
	)
	s := startOne(t, prog("{{.N}}", "\tN int\n\tLast string\n", "N: 4", ""))
	step(t, s, "a method", prog("{{.Twice}}", "\tN int\n\tLast string\n", "N: 4", twice), Patched, "8")
	step(t, s, "fields, and a method that uses them", prog("{{.Twice}} {{.Full}}", "\tFirst string\n\tN int\n\tLast string\n", "\"a\", 4, \"b\"", twice+full), Patched, "8 a/b")
	step(t, s, "a method alone", prog("{{.Twice}} {{.Full}}", "\tFirst string\n\tN int\n\tLast string\n", "\"a\", 4, \"b\"", strings.Replace(twice, "* 2", "* 2 + 1", 1)+full), Patched, "9 a/b")
	step(t, s, "a field removed, and a method", prog("{{.Twice}}", "\tFirst string\n\tN int\n", "\"a\", 4", twice), Patched, "8")
	step(t, s, "another signature", prog("{{.Twice 5}}", "\tFirst string\n\tN int\n", "\"a\", 4", "func (r *Row) Twice(n int) int { return r.N * n }\n\n"), Patched, "20")
}

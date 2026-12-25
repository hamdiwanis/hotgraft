package main

import (
	"go/format"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestHeader(t *testing.T) {
	tags := map[string]bool{"linux": true, "amd64": true, "go1.27": true}
	for _, tc := range []struct {
		src    string
		recipe []string
		ok     bool
	}{
		{"// run\n\n// Copyright\n\npackage main\n", []string{"run"}, true},
		{"//run -gcflags -l=4 arg\npackage main\n", []string{"run", "-gcflags", "-l=4", "arg"}, true},
		{"// run -gcflags='all=-N -l' \"a b\"\r\n\r\npackage main\r\n", []string{"run", "-gcflags=all=-N -l", "a b"}, true},
		{"//go:build linux && !go1.28\n\n// run\n\npackage main\n", []string{"run"}, true},
		{"// run\n\n//go:build arm64\n\npackage main\n", nil, false},
		{"// Copyright\n\n// run\n\npackage main\n", []string{"Copyright"}, true},
		{"package main\n\n// run\n", nil, true},
	} {
		recipe, ok := header(tc.src, tags)
		if ok != tc.ok || !slices.Equal(recipe, tc.recipe) {
			t.Errorf("header(%q) = %q, %v; want %q, %v", tc.src, recipe, ok, tc.recipe, tc.ok)
		}
	}
}

func TestFindPrograms(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"b.go":           "// run b1.go -x y\n\npackage main\n",
		"b1.go":          "// skip\n\npackage main\n",
		"a/z.go":         "// run -goexperiment fieldtrack -race\n\npackage main\n",
		"a/compile.go":   "// compile\n\npackage p\n",
		"cgo.go":         "// run\n\npackage main\n\nimport \"C\"\n",
		"other.dir/a.go": "// run\n\npackage main\n",
		"notes.txt":      "// run\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findPrograms(dir, nil)
	want := []program{
		{name: "a/z.go", src: "// run -goexperiment fieldtrack -race\n\npackage main\n", more: map[string]string{}, flags: []string{"-race"}, env: []string{"GOEXPERIMENT=fieldtrack"}},
		{name: "b.go", src: "// run b1.go -x y\n\npackage main\n", more: map[string]string{"b1.go": "// skip\n\npackage main\n"}, flags: []string{"-x"}, args: []string{"y"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
}

func TestPart(t *testing.T) {
	var all []program
	for _, name := range strings.Fields("a b c d e f g h i j") {
		all = append(all, program{name: name})
	}
	seen := map[string]int{}
	for _, shard := range []string{"1/3", "2/3", "3/3"} {
		list, err := part(all, shard)
		if err != nil || len(list) < 3 || len(list) > 4 {
			t.Errorf("%s: %d programs, %v", shard, len(list), err)
		}
		for _, p := range list {
			seen[p.name]++
		}
	}
	for _, p := range all {
		if seen[p.name] != 1 {
			t.Errorf("%s is in %d parts", p.name, seen[p.name])
		}
	}
	for _, shard := range []string{"", "1", "0/3", "4/3", "1/0", "1/3x", "-1/3"} {
		if _, err := part(all, shard); err == nil {
			t.Errorf("-shard %q is accepted", shard)
		}
	}
}

func TestInstrument(t *testing.T) {
	const src = `// run

package main // the program

import "fmt"

type T struct{}

func (T) init() string {
	return "a"
}

func init() { fmt.Println("init") }

//line other.go:100
func main() {
	fmt.Println(T{}.init(), func() int { return 1 }())
}

func asm()
`
	replace := func(s string, oldnew ...string) string {
		for i := 0; i < len(oldnew); i += 2 {
			if strings.Count(s, oldnew[i]) != 1 {
				t.Fatalf("%q is not in there once", oldnew[i])
			}
		}
		return strings.NewReplacer(oldnew...).Replace(s)
	}
	const (
		head = `package main; import host_ "example.com/app/host"`
		main = "func main() { host_.Main(main_) }; func main_() {"
	)
	want := versions{
		empty: head + strings.Repeat("\n", 15) + main + "}\n",
		all:   replace(src, "package main", head, "init() string {", "init() string { host_.Old(9);", "func main() {", main+" host_.Old(16);"),
		saved: replace(src, "package main", head, "func main() {", main),
	}
	got, err := instrument(src)
	if err != nil || got != want {
		t.Errorf("%v\ngot  %q\nwant %q", err, got, want)
	}
	for _, s := range []string{got.empty, got.all, got.saved} {
		if _, err := format.Source([]byte(s)); err != nil {
			t.Error(err)
		}
		if lines := strings.Split(s, "\n"); len(lines) < 16 || !strings.HasPrefix(lines[15], "func main() {") {
			t.Errorf("main is not in line 16:\n%s", s)
		}
	}
	if _, err := instrument("package main\n\nfunc (T) main() {}\n"); err == nil {
		t.Error("a program without main is accepted")
	}
}

func TestClean(t *testing.T) {
	const out = `from init
@@READY
@@START
2026/12/25 07:59:02 hello
panic: boom

goroutine 1 [running]:
main.f(0xc000012345, 0x7?)
	/tmp/x/a.go:7 +0x1d

goroutine 5 gp=0xc000006c40 m=nil [IO wait]:
internal/poll.runtime_pollWait(0x7f0e, 0x72)
	/go/src/runtime/netpoll.go:351 +0x85
github.com/hamdiwanis/hotgraft/agent.serve(0x1)
	/h/agent/agent.go:120 +0x10
created by github.com/hamdiwanis/hotgraft/agent.init.0 in goroutine 1
	/h/agent/agent.go:80 +0x20

goroutine 6 [select]:
main.g()
	/tmp/x/a.go:9 +0x33
hgo ✗ program exited: exit status 2
`
	const want = `TIME hello
panic: boom

goroutine N [running]:
main.f(0x_, 0x_)
	/tmp/x/a.go:7

goroutine N [select]:
main.g()
	/tmp/x/a.go:9`
	if got := strings.ReplaceAll(clean(out), "TMP/", "/tmp/x/"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for _, end := range []string{"hgo · program exited\n", "hgo ✗ program crashed: panic: boom\nhgo · waiting for the next save\n"} {
		if got := clean("@@START\nhalf a line" + end); got != "half a line" {
			t.Errorf("got %q", got)
		}
	}
}

func TestExcerpt(t *testing.T) {
	a := strings.Repeat("same\n", 100) + "a" + strings.Repeat("\nmore", 100)
	b := strings.Repeat("same\n", 100) + "b"
	from := firstDifference(a, b)
	if from != 100 {
		t.Errorf("the first difference is after %d lines, want 100", from)
	}
	if got, want := excerpt(b, from), "[90 lines, the same in both]\n"+strings.Repeat("same\n", 10)+"b"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := excerpt(a, from); !strings.HasSuffix(got, "\nmore\n[51 more lines]") || strings.Count(got, "\n") != 61 {
		t.Errorf("got\n%s", got)
	}
	if got := excerpt("", from); got != "" {
		t.Errorf("of nothing: %q", got)
	}
}

func TestExpected(t *testing.T) {
	if _, err := parseExpected(expectedList); err != nil {
		t.Error(err)
	}
	for _, text := range []string{"a.go\n", "== new\na.go\n", "== old: x\n", "== : x\n"} {
		if _, err := parseExpected(text); err == nil {
			t.Errorf("%q is accepted", text)
		}
	}
	want, err := parseExpected("# why\n\n== new: new global\na.go\nb.go\r\n\n== new all: -race\nb.go\n\n== new: skipped\nd.go\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode string
		o          outcome
		bad        bool
		text       string
	}{
		{"a.go", "new", outcome{kind: restarted, reasons: []string{"new global set by init: main.x"}}, false, ""},
		{"a.go", "all", outcome{kind: restarted, reasons: []string{"new global set by init: main.x"}}, true, "restarted: new global set by init: main.x (not in expected.txt)"},
		{"a.go", "new", outcome{kind: restarted, reasons: []string{"new global: main.x", "type changed: main.T"}}, false, "another reason than in expected.txt: type changed: main.T"},
		{"a.go", "new", outcome{kind: same}, false, "patches now, so it can go from expected.txt: new global"},
		{"a.go", "all", outcome{kind: same}, false, ""},
		{"c.go", "all", outcome{kind: varies}, false, ""},
		{"b.go", "all", outcome{kind: refused, reasons: []string{"-race is not supported"}}, false, ""},
		{"b.go", "new", outcome{kind: refused, reasons: []string{"-race is not supported"}}, false, ""},
		{"c.go", "new", outcome{kind: refused, reasons: []string{"-race is not supported"}}, true, "refused: -race is not supported (not in expected.txt)"},
		{"a.go", "new", outcome{kind: different, reasons: []string{"x"}}, true, "different: x"}, // whatever the list says
		{"a.go", "new", outcome{kind: broken, reasons: []string{"x"}}, true, "not checked: x"},
		{"c.go", "new", outcome{kind: skipped, reasons: []string{"x"}}, false, "skipped: x"},
		{"d.go", "new", outcome{kind: skipped}, false, ""},
	} {
		if bad, text := want.judge(tc.name, tc.mode, tc.o); bad != tc.bad || text != tc.text {
			t.Errorf("%s (%s) %s: %v %q, want %v %q", tc.name, tc.mode, tc.o, bad, text, tc.bad, tc.text)
		}
	}
	if !want.skips("d.go", "new") || want.skips("d.go", "all") || want.skips("a.go", "new") {
		t.Error("only d.go with new is to be skipped")
	}
}

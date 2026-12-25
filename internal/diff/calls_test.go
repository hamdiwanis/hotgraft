package diff

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const callsSrc = `package app

import "sync"

var once sync.Once

var seed = first()

func first() int { return second() }

func second() int { return 1 }

type T struct{ n int }

func (t *T) Open() { t.n = helper() }

func helper() int { return 2 }

func Main(run func()) {
	t := new(T)
	t.Open()
	func() { inside() }()
	run()
	for _, s := range steps {
		s()
	}
	use(t)
}

func use(r runner) { r.Run() }

var text = "x"

var steps = []func(){step}

func step() { step2() }

func step2() { println(text) }

type runner interface{ Run() }

func (t *T) Run() { run() }

func run() {}

func (t *T) Other() {}

func inside() {}

func Get() int {
	once.Do(func() { lazy() })
	return other()
}

func lazy() {}

func other() int { return seed }

func Value() func() int { return other }
`

// Once finds what ran before the tests, but not what the tests call.
func TestOnce(t *testing.T) {
	dir := t.TempDir()
	pkg := compilePkg(t, dir, "a", "example.com/app", callsSrc)
	refs, err := Calls(pkg.File, "example.com/app")
	if err != nil {
		t.Fatal(err)
	}
	if r := refs["example.com/app.Value"]; !slices.Equal(r.Values, []string{"example.com/app.other"}) || len(r.Calls) != 0 {
		t.Errorf("Value: %+v", r)
	}
	// The program that hgo test makes calls Main.
	refs["main.main"] = Refs{Calls: []string{"example.com/app.Main", "os.Exit"}}
	got, maybe := Once(refs, []string{"main", "example.com/app"})
	want := map[string]string{"main.main": ""}
	for f, by := range map[string]string{
		"init": "", "first": "init", "second": "first",
		"Main": "main.main", "(*T).Open": "Main", "helper": "(*T).Open", "Main.func1": "Main", "inside": "Main.func1", "use": "Main",
		"Get.func1": "", "lazy": "Get.func1",
	} {
		if by != "" && by != "main.main" {
			by = "example.com/app." + by
		}
		want["example.com/app."+f] = by
	}
	if !maps.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	var names []string
	for f := range maybe {
		names = append(names, strings.TrimPrefix(f, "example.com/app."))
	}
	slices.Sort(names)
	if want := []string{"(*T).Run", "run", "step", "step2"}; !slices.Equal(names, want) {
		t.Errorf("may have run: %q, want %q", names, want)
	}

	vars, err := Vars(pkg.File, "example.com/app")
	if want := map[string]int64{"example.com/app.once": 12, "example.com/app.seed": 8, "example.com/app.steps": 24, "example.com/app.text": 16}; err != nil || !maps.Equal(vars, want) {
		t.Errorf("Vars: %v, %v, want %v", vars, err, want)
	}
}

func TestMoved(t *testing.T) {
	const src = "package app\n\nfunc a() int { return 1 }\n\nfunc b() int {\n\treturn a()\n}\n"
	dir := t.TempDir()
	obj := func(name, src string) string {
		t.Helper()
		return compilePkg(t, dir, name, "example.com/app", "//line /src/x_test.go:1:1\n"+src).File
	}
	old := obj("a", src)
	for _, tc := range []struct {
		name, src, suffix string
		want              []string
	}{
		{"nothing", src, "_test.go", nil},
		{"a line before both", "\n" + src, "_test.go", []string{"example.com/app.a", "example.com/app.b"}},
		{"not a test file", "\n" + src, "_other.go", nil},
		{"a line in one", src[:len(src)-2] + "\n}\n", "_test.go", nil},
		{"a line between", "package app\n\nfunc a() int { return 1 }\n\n\nfunc b() int {\n\treturn a()\n}\n", "_test.go", []string{"example.com/app.b"}},
	} {
		got, err := Moved(old, obj("b", tc.src), "example.com/app", tc.suffix)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v (%v)", tc.name, got, tc.want, err)
		}
	}
	if _, err := Moved(old, filepath.Join(dir, "none.o"), "example.com/app", ""); !os.IsNotExist(err) {
		t.Errorf("no object: %v", err)
	}
}

package diff

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The same spelling can mean another type once an import or an alias changes.
func TestSignatureImports(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		want                []string
	}{
		{"another package under the same name", "import m \"x/v1\"\nfunc F(u *m.User) {}", "import m \"x/v2\"\nfunc F(u *m.User) {}", []string{"F"}},
		{"another major version", "import \"x/model\"\nfunc F(u *model.User) {}", "import \"x/model/v2\"\nfunc F(u *model.User) {}", []string{"F"}},
		{"another name for the same package", "import a \"x/m\"\nfunc F(map[string]a.T) {}", "import \"x/m\"\nfunc F(map[string]m.T) {}", nil},
		{"receiver", "import m \"x/v1\"\ntype T[P any] struct{}\nfunc (T[P]) M() m.User { panic(0) }", "import m \"x/v2\"\ntype T[P any] struct{}\nfunc (T[P]) M() m.User { panic(0) }", []string{"T.M"}},
		{"only in the body", "import m \"x/v1\"\nfunc F() { m.Do() }", "import m \"x/v2\"\nfunc F() { m.Do() }", nil},
		{"package with a name of its own", "import (\"x/go-a\"; \"x/b\")\nfunc F(a.T, b.T) {}", "import (\"x/go-a2\"; \"x/b\")\nfunc F(a.T, b.T) {}", []string{"F"}},
		{"dot import", "import . \"x/a\"\nfunc F(x int, t T) {}\nfunc G(int) {}", "import . \"x/b\"\nfunc F(x int, t T) {}\nfunc G(int) {}", []string{"F"}},
		{"parameter named like a package", "import m \"x/v1\"\nfunc F(m int, f func(m int)) {}\nvar _ m.T", "import m \"x/v2\"\nfunc F(m int, f func(m int)) {}\nvar _ m.T", nil},
		{"alias of an import", "import m \"x/v1\"\ntype U = m.User\nfunc F(u *U) {}", "import m \"x/v2\"\ntype U = m.User\nfunc F(u *U) {}", []string{"type U"}},
		{"alias", "type U = int", "type U = string", []string{"type U"}},
		{"alias, two names of one type", "type U = any", "type U = interface{}", nil},
		{"generic alias", "type U[any int] = []any", "type U[any int] = []interface{}", []string{"type U"}},
		{"new alias", "type T int", "type T int\ntype U = T", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, err := Signatures(writeFile(t, t.TempDir(), "package p\n"+tc.before))
			if err != nil {
				t.Fatal(err)
			}
			cur, err := Signatures(writeFile(t, t.TempDir(), "package p\n"+tc.after))
			if err != nil {
				t.Fatal(err)
			}
			if got := SignatureChanges(old, cur); !slices.Equal(got, tc.want) {
				t.Errorf("SignatureChanges = %v, want %v\n%v\n%v", got, tc.want, old, cur)
			}
		})
	}
}

// A closure that has a value of one package must not run code for another's.
func TestClosureImports(t *testing.T) {
	src := "package main\n\nimport s \"sync\"\n\nvar h func()\n\nfunc F() { v := new(s.Mutex); h = func() { v.Lock() } }\n\nfunc main() { F(); h() }\n"
	res := objects(t, "main", src, strings.Replace(src, `"sync"`, `"internal/sync"`, 1))
	if want := map[string]string{"main.F.func1": ""}; !maps.Equal(res.Closures, want) || !slices.Equal(res.Kept, []string{"main.F"}) {
		t.Errorf("closures = %v, kept = %v", res.Closures, res.Kept)
	}
}

// Packages that use a generic function have copies of it, which call what its
// own package imports.
func TestAPIImports(t *testing.T) {
	api := func(src string) string {
		h, err := API(writeFile(t, t.TempDir(), "package p\n"+src))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	const generic, plain = "import m %q\nfunc F[T any](x T) { m.Do(x) }", "import m %q\nfunc F(x int) { m.Do(x) }"
	if api(sprintf(generic, "x/v1")) == api(sprintf(generic, "x/v2")) {
		t.Error("another import of a generic function does not count")
	}
	if api(sprintf(plain, "x/v1")) != api(sprintf(plain, "x/v2")) {
		t.Error("another import of a plain function's body counts")
	}
}

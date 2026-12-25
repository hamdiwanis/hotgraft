package build

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSourceNames(t *testing.T) {
	dir, away := t.TempDir(), t.TempDir()
	a, b, other := filepath.Join(dir, "a.go"), filepath.Join(dir, "b.go"), filepath.Join(away, "other.txt")
	info := &pkgInfo{dir: dir, importPath: "example.com/x", goFiles: []string{"a.go", "b.go"}}
	plain, trimmed := &Builder{}, &Builder{Flags: Flags{Trimpath: true}}
	slash := filepath.ToSlash

	if n := plain.sourceNames(info); n.flags() != nil || n.names[a] != slash(a) || n.located(a+":1:2: x") != a+":1:2: x" {
		t.Errorf("without flags: %+v", n)
	}
	n := trimmed.sourceNames(info)
	if got := n.flags(); !slices.Equal(got, []string{"-trimpath", dir + "=>example.com" + string(filepath.Separator) + "x;"}) && runtime.GOOS != "windows" {
		t.Errorf("-trimpath: %q", got)
	}
	if n.names[a] != "example.com/x/a.go" || n.names[b] != "example.com/x/b.go" {
		t.Errorf("-trimpath: names %v", n.names)
	}
	msg := "example.com/x/a.go:3:4: undefined: y\n\texample.com/x/b.go:5:6: other\nexample.com/z/b.go:1:1: not this"
	if got, want := n.located(msg), a+":3:4: undefined: y\n\t"+b+":5:6: other\nexample.com/z/b.go:1:1: not this"; got != want {
		t.Errorf("located:\n%s\nwant:\n%s", got, want)
	}

	useOverlay(t, map[string]string{b: other})
	n = plain.sourceNames(info)
	if got := n.flags(); !slices.Equal(got, []string{"-trimpath", other + "=>" + b + ";"}) {
		t.Errorf("overlay: %q", got)
	}
	if n.names[a] != slash(a) || n.names[other] != slash(b) {
		t.Errorf("overlay: names %v", n.names)
	}
	if got := n.named(map[string][]byte{a: []byte("A"), other: []byte("B")}); string(got[slash(a)]) != "A" || string(got[slash(b)]) != "B" {
		t.Errorf("overlay: contents %v", got)
	}
	if n = trimmed.sourceNames(info); n.names[other] != "example.com/x/b.go" || !strings.HasPrefix(n.rewrite, other+"=>") {
		t.Errorf("both: %+v", n)
	}
}

func TestAsmDefines(t *testing.T) {
	for _, tc := range []struct{ arch, level, want string }{
		{"amd64", "v3", "-D GOOS_linux -D GOARCH_amd64 -D GOAMD64_v3"},
		{"arm64", "v8.0", "-D GOOS_linux -D GOARCH_arm64"},
		{"arm64", "v8.0,lse", "-D GOOS_linux -D GOARCH_arm64 -D GOARM64_LSE"},
		{"arm64", "v8.1", "-D GOOS_linux -D GOARCH_arm64 -D GOARM64_LSE"},
		{"arm64", "v9.0,crypto", "-D GOOS_linux -D GOARCH_arm64 -D GOARM64_LSE"},
	} {
		env := map[string]string{"GOOS": "linux", "GOARCH": tc.arch, "GO" + strings.ToUpper(tc.arch): tc.level}
		if got := strings.Join(asmDefines(env), " "); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.arch, tc.level, got, tc.want)
		}
	}
}

func TestTrace(t *testing.T) {
	var out strings.Builder
	Flags{X: &out}.trace("/a b", []string{"GOWORK=/w"}, "go", []string{"tool", "compile", "-o", "x's"})
	if want := "cd '/a b'\nGOWORK=/w go tool compile -o 'x'\\''s'\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	Flags{}.trace("", nil, "go", nil) // prints nothing
}

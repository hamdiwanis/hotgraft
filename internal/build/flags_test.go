package build

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSourceNames(t *testing.T) {
	dir, away, copies := t.TempDir(), t.TempDir(), t.TempDir()
	a, b, other := filepath.Join(dir, "a.go"), filepath.Join(dir, "b.go"), filepath.Join(away, "other.txt")
	info := &pkgInfo{dir: dir, importPath: "example.com/x", goFiles: []string{"a.go", "b.go"}}
	plain, trimmed := &Builder{}, &Builder{Flags: Flags{Trimpath: true}}
	slash := filepath.ToSlash

	n := plain.sourceNames(info, copies)
	if got := n.flags(); !slices.Equal(got, []string{"-trimpath", copies + "=>" + dir + ";"}) || n.names[a] != slash(a) {
		t.Errorf("without flags: %+v", n)
	}
	if got, want := n.located(filepath.Join(copies, "a.go")+":1:2: x\n"+a+":3: y"), a+":1:2: x\n"+a+":3: y"; got != want {
		t.Errorf("located:\n%s\nwant:\n%s", got, want)
	}
	n = trimmed.sourceNames(info, copies)
	if got := n.flags(); !slices.Equal(got, []string{"-trimpath", copies + "=>example.com/x;" + dir + "=>example.com/x;"}) {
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
	n = plain.sourceNames(info, copies)
	if n.names[a] != slash(a) || n.names[other] != slash(b) {
		t.Errorf("overlay: names %v", n.names)
	}
	if got := n.named(map[string][]byte{a: []byte("A"), other: []byte("B")}); string(got[slash(a)]) != "A" || string(got[slash(b)]) != "B" {
		t.Errorf("overlay: contents %v", got)
	}
	if got, want := n.located(filepath.Join(copies, "a.go")+":1: x\n"+filepath.Join(copies, "b.go")+":2: y"), a+":1: x\n"+other+":2: y"; got != want {
		t.Errorf("overlay: located:\n%s\nwant:\n%s", got, want)
	}
	if n = trimmed.sourceNames(info, copies); n.names[other] != "example.com/x/b.go" {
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

// A copy that begins with LineDirective goes by the name of the original.
func TestLineDirective(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my app")
	copied, orig := filepath.Join(dir, "zzz.go"), filepath.Join(dir, "a_test.go")
	info := &pkgInfo{importPath: "example.com/x", dir: dir, goFiles: []string{"zzz.go"}}
	data := map[string][]byte{copied: []byte(LineDirective(orig) + "package x\n")}
	for name, want := range map[bool]string{false: filepath.ToSlash(orig), true: "example.com/x/a_test.go"} {
		n := (&Builder{Flags: Flags{Trimpath: name}}).sourceNames(info, filepath.Join(dir, "copies"))
		got := n.named(data)
		if len(got) != 1 || string(got[want]) != "package x\n" {
			t.Errorf("trimpath %v: %q, want %s", name, got, want)
		}
		if msg := n.located(want + ":3:1: undefined: y"); msg != orig+":3:1: undefined: y" {
			t.Errorf("trimpath %v: message %q", name, msg)
		}
	}
}

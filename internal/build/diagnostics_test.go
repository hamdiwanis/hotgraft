package build

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseDiagnostics(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(t.TempDir(), "my code", "x.go")
	in := func(p string) string { return filepath.Join(dir, filepath.FromSlash(p)) }
	for _, tc := range []struct {
		name, output string
		want         []Diagnostic
	}{
		{"compiler, by go build", "# example.com/app/sub\nsub/sub.go:4:6: declared and not used: a\n./main.go:5:9: too many return values\n\thave (number)\n\twant ()\n../lib/l.go:1:2: x\n",
			[]Diagnostic{{in("sub/sub.go"), 4, 6, "declared and not used: a"}, {in("main.go"), 5, 9, "too many return values\n\thave (number)\n\twant ()"}, {in("../lib/l.go"), 1, 2, "x"}}},
		{"compiler, absolute", other + ":13:30: undefined: x2\n" + other + ":14:1: too many errors",
			[]Diagnostic{{other, 13, 30, "undefined: x2"}, {other, 14, 1, "too many errors"}}},
		{"go list, twice the same", "a.go:3:8: no required module provides package example.com/nope; to add it:\n\tgo get example.com/nope\r\na.go:4:8: package nostd is not in std (/go/src/nostd)\na.go:4:8: package nostd is not in std (/go/src/nostd)\n",
			[]Diagnostic{{in("a.go"), 3, 8, "no required module provides package example.com/nope; to add it:\n\tgo get example.com/nope"}, {in("a.go"), 4, 8, "package nostd is not in std (/go/src/nostd)"}}},
		{"no column", "go: errors parsing go.mod:\ngo.mod:5: unknown directive: foo\n", []Diagnostic{{in("go.mod"), 5, 0, "unknown directive: foo"}}},
		{"no place", "go: cannot find main module\n\ttab\nnote: a.go: b\n", nil},
	} {
		if got := ParseDiagnostics(tc.output, dir); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\ngot  %q\nwant %q", tc.name, got, tc.want)
		}
	}
	err := fmt.Errorf("listing: %w", &CmdError{"go list", errors.New("exit status 1"), "a.go:1:2: x\n", dir})
	if got, want := Diagnostics(err), []Diagnostic{{in("a.go"), 1, 2, "x"}}; !slices.Equal(got, want) {
		t.Errorf("of a go command that failed: %v, want %v", got, want)
	}
	if got := Diagnostics(errors.New("a.go:1:2: x")); got != nil {
		t.Errorf("of another error: %v", got)
	}
}

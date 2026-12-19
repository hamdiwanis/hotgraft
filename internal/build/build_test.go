package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestSymbolPackage(t *testing.T) {
	for sym, want := range map[string]string{
		"strings.Title":                            "strings",
		"crypto/sha1.Sum":                          "crypto/sha1",
		"crypto/sha1.(*digest).Write":              "crypto/sha1",
		"type:crypto/internal/fips140/sha1.digest": "crypto/internal/fips140/sha1",
		"slices.Sort[go.shape.[]uint8]":            "slices",
		"example.com/a/b.F[example.com/c.T]":       "example.com/a/b",
		"go:string.\"x\"":                          "",
		"main.helper":                              "main",
		"golang.org/x/text/cases.(*Caser).String":  "golang.org/x/text/cases",
		"type:*strings.Builder":                    "strings",
		"type:[]net/http.Header":                   "net/http",
		"type:[4]example.com/a.T":                  "example.com/a",
		"type:map[string]int":                      "",
		"example.com/lib%2ev1.Hello":               "example.com/lib.v1",
		"type:*example.com/lib%2ev1.T":             "example.com/lib.v1",
	} {
		if got := SymbolPackage(sym); got != want {
			t.Errorf("SymbolPackage(%q) = %q, want %q", sym, got, want)
		}
	}
}

func TestLangVersion(t *testing.T) {
	for in, want := range map[string]string{"1.21": "go1.21", "1.22.3": "go1.22", "1.27rc1": "go1.27", "": ""} {
		if got := langVersion(in); got != want {
			t.Errorf("langVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportData(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "p.go")
	if err := os.WriteFile(src, []byte("package p\n\nconst Limit = 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	obj := filepath.Join(dir, "p.o")
	c := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "tool", "compile", "-p", "example.com/p", "-o", obj, src)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}
	data, err := ExportData(obj)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Error("no export data")
	}
	if _, err := ExportData(src); err == nil {
		t.Error("ExportData of a source file succeeded")
	}
}

func TestOverrideImportCfg(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "importcfg")
	in := "packagefile fmt=/cache/fmt.a\npackagefile example.com/store=/cache/store.a\nimportmap x=y\n"
	if err := os.WriteFile(cfg, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := overrideImportCfg(cfg, map[string]string{"example.com/store": "/tmp/base.o"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	want := "packagefile fmt=/cache/fmt.a\npackagefile example.com/store=/tmp/base.o\nimportmap x=y\n"
	if string(data) != want {
		t.Errorf("got\n%s\nwant\n%s", data, want)
	}
}

func TestStamp(t *testing.T) {
	dir := t.TempDir()
	mod := filepath.Join(dir, "go.mod")
	os.WriteFile(mod, []byte("module a\n"), 0o644)
	files := []string{mod, filepath.Join(dir, "go.sum")}
	a := stamp(files)
	os.WriteFile(mod, []byte("module a\n"), 0o644) // rewritten, same content
	if stamp(files) != a {
		t.Error("stamp changed when only the modification time did")
	}
	os.WriteFile(mod, []byte("module a\n\nrequire b v1.0.0\n"), 0o644)
	if stamp(files) == a {
		t.Error("stamp did not change with go.mod")
	}
}

func TestParseImports(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nimport (\n\t\"fmt\"\n\tx \"example.com/x\"\n)\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b_linux.go"), []byte("package a\n\nimport \"os\"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package a\n\nimport \"testing\"\n"), 0o644)
	got, err := ParseImports(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Every file counts, whatever its build constraints; tests do not.
	if want := []string{"example.com/x", "fmt", "os"}; !slices.Equal(got, want) {
		t.Errorf("ParseImports = %v, want %v", got, want)
	}
}

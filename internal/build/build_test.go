package build

import "testing"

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

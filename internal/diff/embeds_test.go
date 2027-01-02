package diff

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// compileEmbeds compiles src with the files that its //go:embed lines name, and
// those below a folder that they name.
func compileEmbeds(t *testing.T, name, src string, files map[string]string) Object {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	cfg := struct {
		Patterns map[string][]string
		Files    map[string]string
	}{map[string][]string{}, map[string]string{}}
	for f, data := range files {
		cfg.Files[f] = filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(cfg.Files[f]), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.Files[f], []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, lines := range Embedding(map[string][]byte{"x.go": []byte(src)}) {
		for _, p := range strings.Fields(lines) {
			for f := range files {
				if f == p || strings.HasPrefix(f, p+"/") {
					cfg.Patterns[p] = append(cfg.Patterns[p], f)
				}
			}
			slices.Sort(cfg.Patterns[p])
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in, out, embedcfg := filepath.Join(dir, "x.go"), filepath.Join(dir, "x.o"), filepath.Join(dir, "embedcfg")
	if err := os.WriteFile(embedcfg, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "tool", "compile", "-p", "main", "-l", "-importcfg", importcfg(t), "-embedcfg", embedcfg, "-o", out, in)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, b)
	}
	return Object{File: out}
}

func TestEmbedding(t *testing.T) {
	src := `package p

import "embed"

//go:embed a b
//go:embed	c
var tree embed.FS

// Of x.
//
//go:embed "x y"

var x string

var (
	// Not //go:embed here.
	none string
	//go:embed z
	z, _ = "", 1
)

/*
//go:embed q
*/
var q string
`
	got := Embedding(map[string][]byte{"a.go": []byte(src), "b.go": []byte("package p\n\nvar other string\n")})
	if want := (map[string]string{"tree": "a b\nc\n", "x": "\"x y\"\n", "z": "z\n", "_": "z\n"}); !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEmbeds(t *testing.T) {
	const src = `package main

import "embed"

//go:embed a.txt web
var tree embed.FS

//go:embed a.txt
var text string

//go:embed a.txt
var raw []byte

//go:embed web/big.txt
var big string

var copied = tree

func main() { println(text, big, len(raw)); _, _ = tree.Open("."); _, _ = copied.Open(".") }
`
	all := map[string]bool{"tree": true, "text": true, "raw": true, "big": true}
	big := strings.Repeat("0123456789", 1000)
	files := map[string]string{"a.txt": "one", "web/b.txt": "two", "web/big.txt": big, "web/empty.txt": ""}
	with := func(more map[string]string) map[string]string {
		out := maps.Clone(files)
		maps.Copy(out, more)
		maps.DeleteFunc(out, func(_, data string) bool { return data == "-" })
		return out
	}
	old := compileEmbeds(t, "old", src, files)
	for _, tc := range []struct {
		name string
		src  string // "" if it is the same
		new  map[string]string
		vars map[string]bool
		want string // the variables that get files, and which
	}{
		{"nothing", "", files, all, ""},
		{"all", "", with(map[string]string{"a.txt": "longer"}), all, "main.raw shrinks=false one>longer|main.text shrinks=false one>longer|main.tree shrinks=false a.txt one>longer"},
		{"shorter", "", with(map[string]string{"a.txt": ""}), all, "main.raw shrinks=true one>|main.text shrinks=true one>|main.tree shrinks=false a.txt one>"},
		{"large", "", with(map[string]string{"web/big.txt": big + "x"}), all, fmt.Sprintf("main.big shrinks=false %s>%sx|main.tree shrinks=false web/big.txt %s>%sx", big, big, big, big)},
		{"added and removed", "", with(map[string]string{"web/b.txt": "-", "web/new/c.txt": "c"}), all, "main.tree shrinks=false web/b.txt two>- web/new/ -> web/new/c.txt ->c"},
		{"with code", strings.Replace(src, "println(", "println(1, ", 1), with(map[string]string{"web/empty.txt": "x"}), all, "main.tree shrinks=false web/empty.txt >x"},
		{"another order", "", files, all, ""},
	} {
		now := compileEmbeds(t, "new", cmp.Or(tc.src, src), tc.new)
		now.Embeds, now.SetEmbeds = tc.vars, true
		res, err := Objects(old, now, "main")
		if err != nil {
			t.Fatal(err)
		}
		if got := describeEmbeds(res.Embeds); got != tc.want || len(res.Warnings) > 0 {
			t.Errorf("%s: got %.300s\nwant %.300s\nwarnings %q", tc.name, got, tc.want, res.Warnings)
		}
		if res.Nothing() != (tc.want == "") || res.NoCode() != (tc.src == "") {
			t.Errorf("%s: Nothing is %v, NoCode %v", tc.name, res.Nothing(), res.NoCode())
		}

		// Without leave to set them, it is a reason to restart.
		now.SetEmbeds = false
		if res, err = Objects(old, now, "main"); err != nil {
			t.Fatal(err)
		}
		if want := len(strings.Split(tc.want, "|")); tc.want == "" && len(res.Warnings) > 0 || tc.want != "" && len(res.Warnings) != want || len(res.Embeds)+len(res.Values) > 0 {
			t.Errorf("%s, not to be set: %d, warnings %.300q", tc.name, len(res.Embeds), res.Warnings)
		}
		for _, w := range res.Warnings {
			if slices.Contains(res.EmbedWarnings, w) != strings.HasPrefix(w, "initial value changed") {
				t.Errorf("%s, not to be set: %q is not for files", tc.name, w)
			}
		}
	}

	// Variables that have no file any more, or are of another type.
	now := with(map[string]string{"a.txt": "longer"})
	for _, tc := range []struct{ name, was, is string }{
		{"no line now", "//go:embed a.txt\nvar text string", "var text = f()\n\nfunc f() string { return \"\" }"},
		{"another type", "//go:embed a.txt\nvar text string", "//go:embed a.txt\nvar text embed.FS"},
	} {
		is := compileEmbeds(t, "new", strings.NewReplacer(tc.was, tc.is, "println(text", "println(&text").Replace(src), now)
		is.Embeds, is.SetEmbeds = map[string]bool{"tree": true, "raw": true, "big": true}, true
		if tc.name == "another type" {
			is.Embeds["text"] = true
		}
		res, err := Objects(old, is, "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) == 0 || slices.ContainsFunc(res.Embeds, func(v EmbedVar) bool { return v.Name == "main.text" }) {
			t.Errorf("%s: %s, warnings %q", tc.name, describeEmbeds(res.Embeds), res.Warnings)
		}
	}
}

// describeEmbeds lists what changes in the variables, with "-" for no file.
func describeEmbeds(vs []EmbedVar) string {
	var out []string
	for _, v := range vs {
		line := fmt.Sprintf("%s shrinks=%v", v.Name, v.Shrinks())
		get := func(files []EmbedFile, name string) (string, bool) {
			i := slices.IndexFunc(files, func(f EmbedFile) bool { return f.Name == name })
			if i < 0 {
				return "-", false
			}
			return string(files[i].Data), true
		}
		names := map[string]bool{}
		for _, f := range slices.Concat(v.Was, v.Now) {
			names[f.Name] = true
		}
		for _, n := range slices.Sorted(maps.Keys(names)) {
			was, had := get(v.Was, n)
			now, has := get(v.Now, n)
			if was != now || had != has {
				line += strings.TrimRight(" "+n, " ") + " " + was + ">" + now
			}
		}
		if v.Kind == proto.EmbedFS {
			for _, f := range v.Now {
				if dir := strings.HasSuffix(f.Name, "/"); dir != (f.Hash == string(bytes.Repeat([]byte{0}, 16))) || dir && len(f.Data) > 0 {
					line += " odd:" + f.Name
				}
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "|")
}

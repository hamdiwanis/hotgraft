package build

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func put(t *testing.T, file, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// useOverlay makes FS show replace for the test.
func useOverlay(t *testing.T, replace map[string]string) *Overlay {
	t.Helper()
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "overlay.json")
	put(t, file, string(data))
	o, err := ReadOverlay(file)
	if err != nil {
		t.Fatal(err)
	}
	SetOverlay(o)
	t.Cleanup(func() { SetOverlay(nil) })
	return o
}

func TestOverlay(t *testing.T) {
	dir, away := t.TempDir(), t.TempDir()
	p := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	for _, f := range []string{"keep.go", "swap.go", "gone.go", "was/a.go", "was/b/c.go", "sub/x.go"} {
		put(t, p(f), "disk "+f)
	}
	for _, f := range []string{"swap", "new", "deep", "file"} {
		put(t, filepath.Join(away, f), "away "+f)
	}
	at := func(f string) string { return filepath.Join(away, f) }
	o := useOverlay(t, map[string]string{
		p("swap.go"): at("swap"), p("gone.go"): "", p("only/deep/new.go"): at("new"),
		p("sub/deep.go"): at("deep"), p("was"): at("file"), p("dead.go"): at("nothing"),
	})
	if len(o.Replace()) != 6 || (*Overlay)(nil).Replace() == nil {
		t.Errorf("Replace: %v", o.Replace())
	}
	for f, want := range map[string]string{
		"keep.go": "disk keep.go", "swap.go": "away swap", "gone.go": "", "only/deep/new.go": "away new", "sub/x.go": "disk sub/x.go",
		"sub/deep.go": "away deep", "was": "away file", "was/a.go": "", "was/b/c.go": "", "dead.go": "", "none.go": "",
	} {
		data, err := FS.ReadFile(p(f))
		if string(data) != want || errors.Is(err, fs.ErrNotExist) != (want == "") {
			t.Errorf("ReadFile(%s) = %q, %v, want %q", f, data, err, want)
		}
		data, err = fs.ReadFile(FS.Dir(dir), f)
		if string(data) != want || errors.Is(err, fs.ErrNotExist) != (want == "") {
			t.Errorf("ReadFile(%s) in Dir = %q, %v, want %q", f, data, err, want)
		}
		for _, stat := range []func(string) (os.FileInfo, error){FS.Stat, FS.Lstat} {
			fi, err := stat(p(f))
			if want == "" && !errors.Is(err, fs.ErrNotExist) || want != "" && (err != nil || fi.Name() != filepath.Base(f) || fi.Size() != int64(len(want))) {
				t.Errorf("Stat(%s) = %v, %v", f, fi, err)
			}
		}
	}
	for d, want := range map[string][]string{
		".": {"keep.go", "only/", "sub/", "swap.go", "was"}, "only": {"deep/"}, "only/deep": {"new.go"}, "sub": {"deep.go", "x.go"},
		"was": nil, "was/b": nil, "none": nil,
	} {
		ents, err := FS.ReadDir(p(d))
		var got []string
		for _, e := range ents {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			got = append(got, name)
		}
		if !slices.Equal(got, want) || errors.Is(err, fs.ErrNotExist) != (want == nil) {
			t.Errorf("ReadDir(%s) = %q, %v, want %q", d, got, err, want)
		}
	}
	var all []string
	err := fs.WalkDir(FS.Dir(dir), ".", func(name string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			all = append(all, name)
		}
		return err
	})
	if want := []string{"keep.go", "only/deep/new.go", "sub/deep.go", "sub/x.go", "swap.go", "was"}; err != nil || !slices.Equal(all, want) {
		t.Errorf("the files are %q, %v, want %q", all, err, want)
	}
	if got := FS.Actual(p("swap.go")); got != at("swap") {
		t.Errorf("Actual = %s", got)
	}
	if got := FS.Actual(p("keep.go")); got != p("keep.go") {
		t.Errorf("Actual = %s", got)
	}
	if fi, err := FS.Stat(p("only/deep")); err != nil || !fi.IsDir() {
		t.Errorf("a folder only the overlay has: %v, %v", fi, err)
	}
	if cwd, arg := placeOf(p("only/deep")); cwd != dir || arg != "./only/deep" {
		t.Errorf("placeOf = %s, %s", cwd, arg)
	}
	if cwd, arg := placeOf(p("sub")); cwd != p("sub") || arg != "." {
		t.Errorf("placeOf = %s, %s", cwd, arg)
	}
}

func TestReadOverlayErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "overlay.json")
	if _, err := ReadOverlay(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no file: %v", err)
	}
	for _, data := range []string{"", "[]", `{"Replace": {"": "x"}}`} {
		put(t, file, data)
		if _, err := ReadOverlay(file); err == nil {
			t.Errorf("no error for %q", data)
		}
	}
}

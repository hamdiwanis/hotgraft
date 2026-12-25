package archives

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		f := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(f), 0o755), os.WriteFile(f, []byte(data), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
}

// linkedBy builds the program in dir and returns the archives its linker got.
func linkedBy(t *testing.T, g Go, dir string) map[string]string {
	t.Helper()
	var work string
	// Twice: what the first build compiles, it links from its work folder.
	for _, name := range []string{"one", "two"} {
		msgs, err := g.run(dir, "build", append(slices.Clone(g.Flags), "-work", "-o", filepath.Join(t.TempDir(), name), ".")...)
		if err != nil {
			t.Fatal(err)
		}
		_, work, _ = strings.Cut(msgs, "WORK=")
		work, _, _ = strings.Cut(work, "\n")
		work = strings.TrimSpace(work)
		t.Cleanup(func() { os.RemoveAll(work) })
	}
	cfg, err := os.ReadFile(filepath.Join(work, "b001", "importcfg.link"))
	if err != nil {
		t.Fatal(err)
	}
	return importcfg("cat >importcfg.link\n" + string(cfg) + "EOF\n")
}

func TestLinked(t *testing.T) {
	const lib = "package lib\n\nimport \"strings\"\n\nfunc F() string { return strings.ToUpper(\"f\") }\n"
	const main = "package main\n\nimport \"example.com/app/internal/lib\"\n\nfunc main() { println(lib.F()) }\n"
	const mod = "module example.com/app\n\ngo 1.25\n"
	const dep = "package dep\n\nconst N = 1\n"
	for _, tc := range []struct {
		name    string
		files   map[string]string
		flags   []string // %: the program's folder
		env     []string
		imports []string // of the main package
		cgo     bool
	}{
		{name: "plain", files: map[string]string{"main.go": main}, imports: []string{"example.com/app/internal/lib"}},
		{name: "tags", files: map[string]string{
			"main.go":           strings.Replace(main, "import ", "import _ \"net/http\"\nimport ", 1),
			"internal/lib/x.go": "//go:build x\n\npackage lib\n\nimport _ \"encoding/xml\"\n"},
			flags: []string{"-tags=x"}, imports: []string{"net/http", "example.com/app/internal/lib"}},
		{name: "trimpath", files: map[string]string{"main.go": main}, flags: []string{"-trimpath"}, imports: []string{"example.com/app/internal/lib"}},
		{name: "overlay", files: map[string]string{
			"main.go": main, "x.txt": "package lib\n\nimport _ \"encoding/hex\"\n",
			"overlay.json": `{"Replace":{"%/internal/lib/x.go":"%/x.txt"}}`},
			flags: []string{"-overlay=%/overlay.json"}, imports: []string{"example.com/app/internal/lib"}},
		{name: "replace", files: map[string]string{
			"main.go":    strings.Replace(main, "import ", "import _ \"example.com/dep\"\nimport ", 1),
			"go.mod":     mod + "\nrequire example.com/dep v1.0.0\n\nreplace example.com/dep => ./dep\n",
			"dep/go.mod": "module example.com/dep\n", "dep/dep.go": dep},
			imports: []string{"example.com/dep", "example.com/app/internal/lib"}},
		{name: "vendor", files: map[string]string{
			"main.go": strings.Replace(main, "import ", "import _ \"example.com/dep\"\nimport ", 1),
			"go.mod":  mod + "\nrequire example.com/dep v1.0.0\n", "vendor/example.com/dep/dep.go": dep,
			"vendor/modules.txt": "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\n"},
			imports: []string{"example.com/dep", "example.com/app/internal/lib"}},
		{name: "workspace", files: map[string]string{
			"main.go":   strings.Replace(main, "import ", "import _ \"example.com/dep\"\nimport ", 1),
			"w/go.work": "go 1.25\n\nuse (\n\t..\n\t../dep\n)\n", "dep/go.mod": "module example.com/dep\n", "dep/dep.go": dep},
			env: []string{"GOWORK=%/w/go.work"}, imports: []string{"example.com/dep", "example.com/app/internal/lib"}},
		{name: "cgo", files: map[string]string{
			"main.go": strings.Replace(main, "import ", "// int one(void) { return 1; }\nimport \"C\"\nimport ", 1) + "\nvar _ = C.one()\n"},
			imports: []string{"example.com/app/internal/lib", "runtime/cgo", "syscall"}, cgo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			g := Go{Cmd: filepath.Join(runtime.GOROOT(), "bin", "go"), Flags: []string{"-gcflags=all=-l"}, Env: []string{"GOTOOLCHAIN=local"}}
			if tc.cgo && !cgo(t, g) {
				t.Skip("no cgo")
			}
			at := func(s string) string { return strings.ReplaceAll(s, "%", filepath.ToSlash(dir)) }
			for _, f := range tc.flags {
				g.Flags = append(g.Flags, at(f))
			}
			for _, e := range tc.env {
				g.Env = append(g.Env, at(e))
			}
			write(t, dir, map[string]string{"go.mod": mod, "internal/lib/lib.go": lib})
			for name, data := range tc.files {
				write(t, dir, map[string]string{name: at(data)})
			}

			// Before the program is built, so some may have to be compiled.
			got, err := g.Linked(dir, tc.imports)
			if err != nil {
				t.Fatal(err)
			}
			want := linkedBy(t, g, dir)
			delete(want, "example.com/app") // the main package itself
			if len(want) < 20 {
				t.Fatalf("the linker got %d archives", len(want))
			}
			for pkg, file := range want {
				if got[pkg] != file {
					t.Errorf("%s: got %q, want %q", pkg, got[pkg], file)
				}
			}
			for pkg, file := range got {
				if want[pkg] == "" {
					t.Errorf("%s: %q is not linked in", pkg, file)
				}
				data, err := os.ReadFile(file)
				if err != nil || !strings.HasPrefix(string(data), "!<arch>\n") {
					t.Errorf("%s: %s is not an archive: %v", pkg, file, err)
				}
			}

			// A package of the program that it doesn't import, and that may be
			// in an internal folder, uses the same ones.
			some, err := g.Linked(filepath.Join(dir, "internal", "lib"), []string{"strings"})
			if err != nil {
				t.Fatal(err)
			}
			for pkg, file := range some {
				if want[pkg] != file {
					t.Errorf("%s: got %q for lib, want %q", pkg, file, want[pkg])
				}
			}
			if _, err := os.Stat(filepath.Join(dir, linkDir)); err == nil {
				t.Errorf("%s was left in the program's folder", linkDir)
			}
		})
	}
}

// cgo reports whether there is a C compiler for this platform. CGO_ENABLED and
// a gcc in the PATH don't promise that: on Windows arm64 it can be one for amd64.
func cgo(t *testing.T, g Go) bool {
	c := exec.Command(g.Cmd, "env", "CGO_ENABLED")
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "1" {
		return false
	}
	c = exec.Command(g.Cmd, "build", "runtime/cgo")
	c.Env = append(os.Environ(), g.Env...)
	if out, err := c.CombinedOutput(); err != nil {
		t.Logf("runtime/cgo: %v\n%s", err, out)
		return false
	}
	return true
}

func TestLinkedErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "lib/lib.go": "package lib\n\nvar X int = \"x\"\n"})
	g := Go{Cmd: filepath.Join(runtime.GOROOT(), "bin", "go"), Env: []string{"GOTOOLCHAIN=local"}}
	for pkg, want := range map[string]string{"example.com/app/lib": "# example.com/app/lib\n", "example.com/app/none": "example.com/app/none"} {
		_, err := g.Linked(dir, []string{pkg})
		var e *Error
		if !errors.As(err, &e) || !strings.Contains(e.Stderr, want) {
			t.Errorf("%s: %v, want an error with %q", pkg, err, want)
		}
	}
}

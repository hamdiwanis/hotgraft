//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeFiles creates files (path -> content) under dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const serverMain = `package main

import (
	"fmt"
	"net/http"
	"os"
%s)

func handler(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, %s)
}

func main() {
	http.HandleFunc("/", handler)
	if err := http.ListenAndServe(os.Args[1], nil); err != nil {
		panic(err)
	}
}
`

// TestWorkspace runs a program in a go.work workspace of two modules and
// patches code in both. go.mod and go.work must stay as they were.
func TestWorkspace(t *testing.T) {
	ws := t.TempDir()
	writeFiles(t, ws, map[string]string{
		"go.work":    "go 1.25\n\nuse (\n\t./app\n\t./lib\n)\n",
		"lib/go.mod": "module example.com/lib\n\ngo 1.25\n",
		"lib/lib.go": "package lib\n\nfunc Msg() string { return \"lib v1\" }\n",
		"app/go.mod": "module example.com/app\n\ngo 1.25\n\nrequire example.com/lib v0.0.0\n",
		"app/main.go": strings.Replace(strings.Replace(serverMain, "%s)", "\n\t\"example.com/lib\"\n)", 1),
			"%s", `"app v1 /", lib.Msg()`, 1),
	})
	before := map[string]string{}
	for _, f := range []string{"go.work", "app/go.mod", "lib/go.mod"} {
		b, _ := os.ReadFile(filepath.Join(ws, f))
		before[f] = string(b)
	}
	addr := freeAddr(t)
	s := Start(t, filepath.Join(ws, "app"), ".", addr, addr)
	RunEdits(t, s, []Edit{
		{Name: "main package (same-length string)",
			Saves: []Replace{{"main.go", `"app v1 /"`, `"app v2 /"`}},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/"), "app v2") }},
		{Name: "another workspace module",
			Saves: []Replace{{"../lib/lib.go", `"lib v1"`, `"lib v2"`}},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/"), "lib v2") }},
	})
	for f, b := range before {
		if now, _ := os.ReadFile(filepath.Join(ws, f)); string(now) != b {
			t.Errorf("%s was changed", f)
		}
	}
}

// TestBuildFlags passes -tags and -ldflags -X through hgo run; patches must
// be compiled from the same files and keep the linker-set value.
func TestBuildFlags(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/flags\n\ngo 1.25\n",
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", `"mode", mode, "version", version`, 1),
		"on.go":   "//go:build hot\n\npackage main\n\nconst mode = \"tagged\"\n",
		"off.go":  "//go:build !hot\n\npackage main\n\nconst mode = \"plain\"\n",
		"var.go":  "package main\n\nvar version = \"none\"\n",
	})
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-tags", "hot", "-ldflags", "-X main.version=1.2.3"}, addr)
	if b := s.Body("/"); !strings.Contains(b, "mode tagged version 1.2.3") {
		t.Fatalf("before any patch: %q", b)
	}
	RunEdits(t, s, []Edit{
		{Name: "handler",
			Saves: []Replace{{"main.go", `"mode", mode`, `"MODE", mode`}},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/"), "MODE tagged version 1.2.3") }},
		{Name: "file selected by the tag",
			Saves: []Replace{{"on.go", `"tagged"`, `"TAGGED"`}},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/"), "TAGGED") }},
	})
}

// TestGoflags sets GOFLAGS, which every go command reads, but not the compiler
// that hgo runs itself for a patch.
func TestGoflags(t *testing.T) {
	t.Setenv("GOFLAGS", "-trimpath -mod=readonly -buildvcs=false -tags=hot")
	prog := func(value, mode string) map[string]string {
		return map[string]string{"main.go": serve("", value, ""), "on.go": "//go:build hot\n\npackage main\n\nconst mode = \"" + mode + "\"\n"}
	}
	files := prog(`"mode", mode`, "tagged")
	files["off.go"] = "//go:build !hot\n\npackage main\n\nconst mode = \"plain\"\n"
	s := startOne(t, files)
	if b := s.Body("/"); b != "mode tagged\n" {
		t.Fatalf("before any patch: %q", b)
	}
	step(t, s, "a file selected by the tag", prog(`"mode", mode`, "TAGGED"), Patched, "mode TAGGED")
	step(t, s, "a function that uses it", prog(`"MODE", mode`, "TAGGED"), Patched, "MODE TAGGED")
}

// TestCgo: a main package with cgo files cannot be compiled on its own, so
// hgo restarts it on every change, and it still runs the new code.
func TestCgo(t *testing.T) {
	if out, err := exec.Command(goBin(), "env", "CGO_ENABLED").Output(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Skip("cgo is disabled")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/cgoapp\n\ngo 1.25\n",
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", `"cgo", add(2, 3), lib.Len("abc"), back.Call(3)`, 1),
		"c.go":    "package main\n\n// static int addc(int a, int b) { return a + b; }\nimport \"C\"\n\nfunc add(a, b int) int { return int(C.addc(C.int(a), C.int(b))) }\n",
		"lib/lib.go": `package lib

// #include <stdlib.h>
// #include "len.h"
import "C"

import "unsafe"

func Len(s string) int {
	p := C.CString(s)
	defer func() { C.free(unsafe.Pointer(p)) }()
	return int(C.len(p)) + plain()
}
`,
		"lib/plain.go": "package lib\n\nfunc plain() int { return 100 }\n",
		"lib/len.h":    "int len(const char *s);\nint twice(int n);\n",
		"lib/len.c":    "#include <string.h>\n#include \"len.h\"\n\nint len(const char *s) { return strlen(s); }\nint twice(int n) { return 2*n; }\n",
		"back/back.go": `package back

// extern int goTen(int);
// static int call(int n) { return goTen(n); }
import "C"

func Call(n int) int { return int(C.call(C.int(n))) }
`,
		"back/exp.go": "package back\n\nimport \"C\"\n\n//export goTen\nfunc goTen(n C.int) C.int { return 10 * n }\n",
	})
	main := filepath.Join(dir, "main.go")
	data, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "import (", "import (\n\t\"example.com/cgoapp/back\"\n\t\"example.com/cgoapp/lib\"", 1)
	if err := os.WriteFile(main, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	// CGO_ENABLED=1 doesn't promise a C compiler for this target (Windows
	// arm64 runners have only an x86 gcc): check that go build works first.
	if err := run(dir, goBin(), "build", "-o", filepath.Join(t.TempDir(), "probe"+exe), "."); err != nil {
		t.Skipf("no working C toolchain: %v", err)
	}
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	shows := func(want string) func() bool {
		return func() bool { return strings.Contains(s.Body("/"), want) }
	}
	RunEdits(t, s, []Edit{
		{Name: "handler in a cgo package",
			Saves: []Replace{{"main.go", `"cgo", add(2, 3)`, `"cgo!", add(2, 3)`}},
			Want:  Patched, Check: shows("cgo! 5 103 30")},
		{Name: "function that calls C",
			Saves: []Replace{{"c.go", "C.int(a), C.int(b)", "C.int(a), C.int(10*b)"}},
			Want:  Patched, Check: shows("cgo 32 103 30")},
		{Name: "Go file next to one with cgo",
			Saves: []Replace{{"lib/plain.go", "return 100", "return 200"}},
			Want:  Patched, Check: shows("cgo 5 203 30")},
		{Name: "closure, and lines moved",
			Saves: []Replace{{"lib/lib.go", "	defer func() { C.free", "	n := 1000\n	defer func() { n++; C.free"}, {"lib/lib.go", "+ plain()", "+ plain() + n"}},
			Want:  Patched, Check: shows("cgo 5 1103 30")},
		{Name: "C function that is new to the program",
			Saves: []Replace{{"lib/lib.go", "int(C.len(p))", "int(C.twice(C.len(p)))"}},
			Want:  Restart, Check: shows("cgo 5 106 30")},
		// Back again, the program has no code for a call without the error.
		{Name: "C function called for its error",
			Saves: []Replace{{"c.go", "{ return int(C.addc(C.int(a), C.int(b))) }", "{ n, _ := C.addc(C.int(a), C.int(b)); return int(n) + 1 }"}},
			Want:  Restart, Check: shows("cgo 6 103 30")},
		{Name: "C code in a comment",
			Saves: []Replace{{"c.go", "return a + b;", "return a - b;"}},
			Want:  Restart, Check: shows("cgo -1 103 30")},
		{Name: "C file",
			Saves: []Replace{{"lib/len.c", "return strlen(s);", "return 7*strlen(s);"}},
			Want:  Restart, Check: shows("cgo 5 121 30")},
		{Name: "package that C calls",
			Saves: []Replace{{"back/exp.go", "10 * n", "20 * n"}},
			Want:  Restart, Check: shows("cgo 5 103 60")},
	})
}

// TestRace: -race is refused with an explanation, not silently ignored.
func TestRace(t *testing.T) {
	c := exec.Command(hgo(t), "run", "-race", "./examples/server")
	c.Dir, c.Env = root, env()
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "-race is not supported") {
		t.Fatalf("hgo run -race: err=%v\n%s", err, out)
	}
	// GOFLAGS says the same to every go command. It used to get through, and
	// the first patch ended the program.
	c = exec.Command(hgo(t), "run", "./examples/server")
	c.Dir, c.Env = root, append(env(), "GOFLAGS=-race")
	out, err = c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "GOFLAGS has -race") {
		t.Fatalf("GOFLAGS=-race hgo run: err=%v\n%s", err, out)
	}
}

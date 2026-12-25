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
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", `"cgo", add(2, 3)`, 1),
		"c.go":    "package main\n\n// static int addc(int a, int b) { return a + b; }\nimport \"C\"\n\nfunc add(a, b int) int { return int(C.addc(C.int(a), C.int(b))) }\n",
	})
	// CGO_ENABLED=1 doesn't promise a C compiler for this target (Windows
	// arm64 runners have only an x86 gcc): check that go build works first.
	if err := run(dir, goBin(), "build", "-o", filepath.Join(t.TempDir(), "probe"+exe), "."); err != nil {
		t.Skipf("no working C toolchain: %v", err)
	}
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	RunEdits(t, s, []Edit{
		{Name: "handler in a cgo package",
			Saves: []Replace{{"main.go", `"cgo", add(2, 3)`, `"cgo!", add(2, 3)`}},
			Want:  Restart, Check: func() bool { return strings.Contains(s.Body("/"), "cgo! 5") }},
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

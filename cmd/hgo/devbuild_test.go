package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// ownCache points the cache folder at a new one.
func ownCache(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"HOME", "XDG_CACHE_HOME", "LocalAppData"} {
		t.Setenv(v, home)
	}
	if err := os.MkdirAll(filepath.Join(home, "Library", "Caches"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The agent's source goes into the program: a folder in the cache is used
// only if it holds exactly that.
func TestExtractSource(t *testing.T) {
	ownCache(t)
	dir, err := extractSource()
	if err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(dir, "agent", "agent.go")
	want, err := os.ReadFile(agent)
	if err != nil {
		t.Fatal(err)
	}
	stamp := build.Stamp([]string{agent})
	check := func(name string) {
		t.Helper()
		again, err := extractSource()
		if err != nil || again != dir {
			t.Fatalf("%s: %s, %v, want %s", name, again, err, dir)
		}
		if got, _ := os.ReadFile(agent); string(got) != string(want) {
			t.Errorf("%s: agent.go is not the original", name)
		}
	}
	check("unchanged")
	if build.Stamp([]string{agent}) != stamp {
		t.Error("the source was written again although it was right")
	}
	for name, damage := range map[string]func() error{
		"changed file": func() error { return os.WriteFile(agent, append([]byte("// x\n"), want...), 0o600) },
		"missing file": func() error { return os.Remove(filepath.Join(dir, "go.mod")) },
		"more files": func() error {
			return os.WriteFile(filepath.Join(dir, "agent", "extra.go"), []byte("package agent\n"), 0o600)
		},
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		check(name)
		if _, err := os.Stat(filepath.Join(dir, "agent", "extra.go")); err == nil {
			t.Errorf("%s: extra.go is still there", name)
		}
	}

	// Several at once, starting from nothing.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := extractSource(); err != nil || got != dir {
				t.Errorf("at once: %s, %v", got, err)
			}
		})
	}
	wg.Wait()
	check("after several at once")
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "src-tmp-*"))
	if len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestCheckGoflags(t *testing.T) {
	for _, tc := range []struct{ goflags, refused string }{
		{"", ""},
		{"-trimpath -mod=mod", ""},
		{"-race=false", ""},
		{"-race", "-race"},
		{"--race=1", "-race"},
		{"-trimpath '-race'", "-race"},
		{"-race -race=false", ""},
		{"-tags=race", ""},
		{"-asan", "-asan"},
		{"-cover", "-cover"},
	} {
		t.Run(tc.goflags, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			err := checkGoflags("go", t.TempDir())
			if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused+",")) {
				t.Errorf("checkGoflags = %v, want refused: %q", err, tc.refused)
			}
		})
	}
}

// A program with a profile for the compiler has the same archives as its
// packages have on their own: a new import must not look like a changed
// dependency.
func TestProfile(t *testing.T) {
	for _, v := range []string{"GOCACHE", "GOPATH"} { // in the home folder
		out, err := goOutput("go", ".", nil, "env", v)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(v, strings.TrimSpace(out))
	}
	ownCache(t)
	t.Setenv("GOWORK", "off")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const lib = "package lib\n\nimport \"strings\"\n\nfunc F() string { return strings.ToUpper(\"f\") }\n"
	write(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.25\n")
	write(t, filepath.Join(dir, "main.go"), "package main\n\nimport \"example.com/app/lib\"\n\nfunc main() { println(lib.F()) }\n")
	write(t, filepath.Join(dir, "lib", "lib.go"), lib)
	var profile bytes.Buffer
	if err := pprof.StartCPUProfile(&profile); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		_ = strings.Repeat("x", 1000)
	}
	pprof.StopCPUProfile()
	write(t, filepath.Join(dir, "default.pgo"), profile.String())

	dev, err := prepareDevBuild("go", dir, devOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b := &build.Builder{Go: "go", ListFlags: dev.Flags, Env: dev.Env}
	if _, err := b.Load(dir); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "lib", "lib.go"), strings.Replace(lib, "import ", "import _ \"strconv\"\nimport ", 1))
	if _, err := b.Own(filepath.Join(dir, "lib")); err != nil {
		t.Error(err)
	}
}

func TestVendorDir(t *testing.T) {
	const module, workspace = "# example.com/x v1.0.0\n## explicit\n", "## workspace\n# example.com/x v1.0.0\n"
	for _, tc := range []struct {
		name, goVersion, modulesTxt, goflags string
		inWork                               bool
		want                                 bool
	}{
		{"module", "1.25", module, "", false, true},
		{"old go line", "1.13", module, "", false, false},
		{"old go line, asked for", "1.13", module, "-mod=vendor", false, true},
		{"turned off", "1.25", module, "-mod=mod", false, false},
		{"among other flags", "1.25", module, "-v --mod=readonly", false, false},
		{"workspace", "1.25", workspace, "", true, true},
		{"workspace, vendored for a module", "1.25", module, "", true, false},
		{"module, vendored for a workspace", "1.25", workspace, "", false, false},
		{"no folder", "1.25", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			t.Setenv("GOWORK", "off")
			dir := t.TempDir()
			goMod, gowork, want := filepath.Join(dir, "go.mod"), "", ""
			vendor := filepath.Join(dir, "vendor")
			if tc.inWork {
				goMod, gowork = filepath.Join(dir, "app", "go.mod"), filepath.Join(dir, "go.work")
			}
			write(t, goMod, "module example.com/app\n\ngo "+tc.goVersion+"\n")
			if tc.modulesTxt != "" {
				write(t, filepath.Join(vendor, "modules.txt"), tc.modulesTxt)
			}
			if tc.want {
				want = vendor
			}
			if got, err := vendorDir("go", dir, goMod, tc.goVersion, gowork); err != nil || got != want {
				t.Errorf("got %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestVendorWorkspace(t *testing.T) {
	root := t.TempDir()
	vendor, work := filepath.Join(root, "app", "vendor"), filepath.Join(root, "cache", "dev-1")
	dst := filepath.Join(work, "vendor")
	abs := filepath.ToSlash(filepath.Join(root, "elsewhere"))
	write(t, filepath.Join(vendor, "modules.txt"), strings.Join([]string{
		"# example.com/a v1.0.0", "## explicit; go 1.25", "example.com/a",
		"# example.com/b v0.0.0 => ../b", "## explicit", "example.com/b",
		"# example.com/c v1.0.0 => example.com/fork v1.2.0",
		"# example.com/d => " + abs,
		"# example.com/w => ./w",
		"",
	}, "\n"))
	write(t, filepath.Join(vendor, "example.com", "a", "a.go"), "package a\n")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time over the first
		if err := vendorWorkspace(vendor, dst, map[string]bool{"example.com/w": true}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dst, "modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"## workspace",
		"# example.com/a v1.0.0", "## explicit; go 1.25", "example.com/a",
		"# example.com/b v0.0.0 => ../../b", "## explicit", "example.com/b",
		"# example.com/c v1.0.0 => example.com/fork v1.2.0",
		"# example.com/d => " + abs,
		"# example.com/w => " + filepath.ToSlash(filepath.Join(root, "app", "w")),
		"",
	}, "\n")
	if string(got) != want {
		t.Errorf("modules.txt:\n%s\nwant:\n%s", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "example.com", "a", "a.go")); err != nil || string(b) != "package a\n" {
		t.Errorf("the vendored package: %q, %v", b, err)
	}
	// Without a vendor folder: gone, and the program's own untouched.
	if err := vendorWorkspace("", dst, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vendor, "example.com", "a", "a.go")); err != nil {
		t.Errorf("the program's vendor folder was damaged: %v", err)
	}
}

// A program that uses package reload has hotgraft's module among its own
// dependencies: hgo's copy of it takes that place.
func TestVendorWorkspaceReload(t *testing.T) {
	root := t.TempDir()
	vendor, dst := filepath.Join(root, "app", "vendor"), filepath.Join(root, "cache", "dev-1", "vendor")
	const mod = "# " + hotgraftModule
	write(t, filepath.Join(vendor, "modules.txt"), strings.Join([]string{
		"# github.com/hamdiwanis/hotgraft-extras v1.0.0 => ../extras",
		mod + " v0.6.0 => ../hotgraft",
		"## explicit; go 1.25",
		hotgraftModule + "/reload",
		"# github.com/hamdiwanis/other v1.0.0",
		mod + " => ../hotgraft",
		"",
	}, "\n"))
	for _, p := range []string{hotgraftModule + "/reload", "github.com/hamdiwanis/other", "github.com/else/x", "example.com/hamdiwanis/hotgraft"} {
		write(t, filepath.Join(vendor, filepath.FromSlash(p), "p.go"), "package p\n")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time over the first
		if err := vendorWorkspace(vendor, dst, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dst, "modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"## workspace",
		"# github.com/hamdiwanis/hotgraft-extras v1.0.0 => ../../extras",
		mod + " v0.6.0",
		"## explicit; go 1.25",
		hotgraftModule + "/reload",
		"# github.com/hamdiwanis/other v1.0.0",
		"",
	}, "\n")
	if string(got) != want {
		t.Errorf("modules.txt:\n%s\nwant:\n%s", got, want)
	}
	for p, there := range map[string]bool{hotgraftModule: false, "github.com/hamdiwanis/other/p.go": true,
		"github.com/else/x/p.go": true, "example.com/hamdiwanis/hotgraft/p.go": true} {
		if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(p))); (err == nil) != there {
			t.Errorf("%s: %v, want it there: %v", p, err, there)
		}
	}
	if _, err := os.Stat(filepath.Join(vendor, filepath.FromSlash(hotgraftModule), "reload", "p.go")); err != nil {
		t.Errorf("the program's vendor folder was damaged: %v", err)
	}
}

func TestWorkspaceCopyReload(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write(t, filepath.Join(root, "app", "go.mod"), "module example.com/app\n\ngo 1.25\n")
	write(t, filepath.Join(root, "graft", "go.mod"), "// a checkout\nmodule \"github.com/hamdiwanis/hotgraft\" // for now\n\ngo 1.25\n")
	work, dst := filepath.Join(root, "go.work"), filepath.Join(root, "copy", "go.work")
	write(t, work, "go 1.25\n\nuse (\n\t./app\n\t./graft\n)\n\nreplace (\n\t"+hotgraftModule+" => ./graft\n\t"+hotgraftModule+
		" v0.6.0 => example.com/fork v1.0.0\n\texample.com/lib => ./lib\n)\n")
	replaced, err := workspaceCopy("go", root, work, filepath.Join(root, "src"), dst)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); strings.Contains(s, "hotgraft") || strings.Contains(s, "graft\n") || !strings.Contains(s, "src") || !strings.Contains(s, "lib") {
		t.Errorf("go.work has something of hotgraft that is not hgo's, or lacks something else:\n%s", s)
	}
	if len(replaced) != 1 || !replaced["example.com/lib"] {
		t.Errorf("replaced = %v, want example.com/lib only", replaced)
	}
}

func TestStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	// A program that ignores SIGTERM is killed, one that handles it is not.
	for _, tc := range []struct {
		name, script string
		code         exitCode
	}{
		{"handles SIGTERM", "trap 'exit 7' TERM; echo; while :; do sleep 0.05; done", 7},
		{"ignores SIGTERM", "trap '' TERM; echo; while :; do sleep 0.05; done", 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mark := filepath.Join(t.TempDir(), "ready")
			p, err := startProcess("sh", []string{"-c", strings.Replace(tc.script, "echo", "echo > '"+mark+"'", 1)})
			if err != nil {
				t.Fatal(err)
			}
			for {
				if _, err := os.Stat(mark); err == nil {
					break
				}
			}
			p.stop()
			if err := p.exitError(); err != tc.code {
				t.Errorf("exit: %v, want %v", err, tc.code)
			}
		})
	}
}

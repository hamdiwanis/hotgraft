//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The flags of go build, on hgo's command line and in GOFLAGS: each has to hold
// for the first build and for the patches after it.

// startFlags is startOne with flags for hgo run.
func startFlags(t *testing.T, files map[string]string, flags ...string) *Session {
	t.Helper()
	dir := t.TempDir()
	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/app\n\ngo 1.25\n"
	}
	writeFiles(t, dir, files)
	addr := freeAddr(t)
	return StartFlags(t, dir, ".", addr, flags, addr)
}

// hgoFails runs hgo run in dir, which has to end with an error, and returns
// what it says.
func hgoFails(t *testing.T, dir string, extraEnv []string, args ...string) string {
	t.Helper()
	c := exec.Command(hgo(t), append([]string{"run", "-go", goBin()}, args...)...)
	c.Dir, c.Env = dir, append(env(), extraEnv...)
	timeout := time.AfterFunc(2*time.Minute, func() { _ = c.Process.Kill() })
	defer timeout.Stop()
	out, err := c.CombinedOutput()
	if err == nil {
		t.Errorf("hgo run %q did not fail:\n%s", args, out)
	}
	return string(out)
}

// whereMain shows the names of source files that are compiled in, and has a
// closure made at startup, which needs the compiler's report about captured
// variables to be patched.
const whereDecls = `
var shift = 0

func where() string {
	_, main, _, _ := runtime.Caller(0)
	return main + " " + store.Where() + " " + made()
}

func maker(name string) func() string {
	return func() string { return "v1 " + name }
}

var made = maker("closure")
`

const whereStore = `package store

import "runtime"

func Where() string { _, f, _, _ := runtime.Caller(0); return "s1 " + f }
`

func TestFlagTrimpath(t *testing.T) {
	test := func(t *testing.T, flags ...string) {
		main := serve("\t\"runtime\"\n\n\t\"example.com/app/store\"", "where()", whereDecls)
		s := startFlags(t, map[string]string{"main.go": main, "store/store.go": whereStore}, flags...)
		if b := s.Body("/"); b != "example.com/app/main.go s1 example.com/app/store/store.go v1 closure\n" {
			t.Fatalf("before any patch: %q", b)
		}
		step(t, s, "another package", map[string]string{"store/store.go": strings.Replace(whereStore, "s1", "s2", 1)}, Patched,
			"example.com/app/main.go s2 example.com/app/store/store.go v1 closure")
		main = strings.Replace(main, "v1 ", "v2 ", 1)
		step(t, s, "a closure made at startup", map[string]string{"main.go": main}, Patched,
			"example.com/app/main.go s2 example.com/app/store/store.go v2 closure")
		main = strings.Replace(main, "main + ", `"m2 " + main + `, 1)
		step(t, s, "the function", map[string]string{"main.go": main}, Patched,
			"m2 example.com/app/main.go s2 example.com/app/store/store.go v2 closure")
		// Messages have the paths of the files.
		save(t, s, map[string]string{"store/store.go": strings.Replace(whereStore, `"s1 "`, "s1", 1)})
		if v, d := s.Verdict(); v != Refused {
			t.Fatalf("a mistake: %s %s", v, d)
		}
		if _, ok := s.Wait(regexp.MustCompile(`^      store.store\.go:5:\d+: undefined: s1`), 5*time.Second); !ok {
			t.Errorf("no compile error with the file's path:\n%s", s.Log())
		}
	}
	t.Run("flag", func(t *testing.T) { test(t, "-trimpath") })
	t.Run("GOFLAGS", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-trimpath")
		test(t)
	})
	t.Run("GOFLAGS overridden", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-trimpath")
		s := startFlags(t, map[string]string{"main.go": serve("\t\"runtime\"\n", "where()", "func where() string { _, f, _, _ := runtime.Caller(0); return f }\n")}, "-trimpath=false")
		if b := s.Body("/"); !filepath.IsAbs(strings.TrimSpace(b)) {
			t.Errorf("the file is %q", b)
		}
	})
}

func TestFlagLdflags(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("\t\"example.com/app/lib.v1\"\n", value, "var version = \"none\"\n"+decls),
			"lib.v1/lib.go": "package lib\n\nvar Name string\n\nvar Unused string\n\nfunc F() string { return Name }\n"}
	}
	for _, tc := range []struct{ name, goflags, flag, page string }{
		{"GOFLAGS", "'-ldflags=-X main.version=1.2 -X main.added=a -X \"example.com/app/lib.v1.Name=b c\" -X=example.com/app/lib.v1.Unused=u -s'", "", "v1 1.2 b c"},
		{"for all packages", "'-ldflags=all=-w -X main.version=1.2 -X main.added=a -X example.com/app/lib.v1.Name=b -X=example.com/app/lib.v1.Unused=u'", "", "v1 1.2 b"},
		{"the command line counts", "-ldflags=-X=main.version=0", "-buildid= -X main.version=1.2 -X main.added=a -X 'example.com/app/lib.v1.Name=b' -X=example.com/app/lib.v1.Unused=u", "v1 1.2 b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			var flags []string
			if tc.flag != "" {
				flags = []string{"-ldflags", tc.flag}
			}
			s := startFlags(t, prog(`"v1", version, lib.F()`, ""), flags...)
			if b := s.Body("/"); b != tc.page+"\n" {
				t.Fatalf("before any patch: %q", b)
			}
			page := strings.Replace(tc.page, "v1", "v2", 1)
			step(t, s, "a patch", prog(`"v2", version, lib.F()`, ""), Patched, page)
			// Variables that the program did not have: the linker gives
			// them their values.
			step(t, s, "a variable nothing used", prog(`"v2", version, lib.F(), lib.Unused`, ""), Restart, page+" u")
			if !strings.Contains(s.Log(), "new variable with a value from -ldflags -X: example.com/app/lib.v1.Unused") {
				t.Errorf("no reason:\n%s", s.Log())
			}
			// In a save of two packages, of which the agent gets main last.
			both := prog(`"v2", version, lib.F(), lib.Unused, added`, "var added string\n")
			both["lib.v1/lib.go"] += "\nfunc G() string { return F() + Name }\n"
			both["main.go"] = strings.Replace(both["main.go"], "lib.Unused, added", "lib.Unused, added, lib.G() != \"\"", 1)
			step(t, s, "a new variable", both, Restart, page+" u a true")
			if !strings.Contains(s.Log(), "new variable with a value from -ldflags -X: main.added") {
				t.Errorf("no reason:\n%s", s.Log())
			}
			step(t, s, "a patch after that", prog(`"v3", version, lib.F(), lib.Unused, added`, "var added string\n"), Patched, strings.Replace(page, "v2", "v3", 1)+" u a")
		})
	}
	t.Run("external linking", func(t *testing.T) {
		files := map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": serve("", `"v1"`, "")}
		// As in TestCgo: a C compiler may be there, but not for this target.
		probe := t.TempDir()
		writeFiles(t, probe, files)
		if err := run(probe, goBin(), "build", "-ldflags=-linkmode=external", "-o", "probe"+exe, "."); err != nil {
			t.Skipf("go build can't link that way here: %v", err)
		}
		s := startFlags(t, files, "-ldflags=-linkmode=external")
		step(t, s, "a patch", map[string]string{"main.go": serve("", `"v2"`, "")}, Patched, "v2")
	})
}

// depMod is a module that replaces its dependency with a folder. Without
// require, only go build -mod=mod can use it.
func depMod(goLine, folder string, required bool) string {
	mod := "module example.com/app\n\ngo " + goLine + "\n\nreplace example.com/dep => ./" + folder + "\n"
	if required {
		mod += "\nrequire example.com/dep v0.0.0-00010101000000-000000000000\n"
	}
	return mod
}

func dep(value string) string {
	return "package dep\n\nfunc F() string { return \"" + value + "\" }\n"
}

// modfileFlags are the two ways hgo adds its agent to a module: a copy of
// go.mod, or for old modules a workspace.
var goLines = map[string]string{"module": "1.25", "workspace": "1.21"}

func TestFlagModfile(t *testing.T) {
	for name, goLine := range goLines {
		t.Run(name, func(t *testing.T) {
			prog := func(value string) map[string]string {
				return map[string]string{"main.go": serve("\t\"example.com/dep\"\n", value, "")}
			}
			files := prog(`"v1", dep.F()`)
			files["go.mod"], files["other.mod"] = depMod(goLine, "dep1", true), depMod(goLine, "dep2", true)
			for _, d := range []string{"dep1", "dep2"} {
				files[d+"/go.mod"], files[d+"/dep.go"] = "module example.com/dep\n", dep(d)
			}
			s := startFlags(t, files, "-modfile", "other.mod")
			if b := s.Body("/"); b != "v1 dep2\n" {
				t.Fatalf("before any patch: %q", b)
			}
			step(t, s, "a patch", prog(`"v2", dep.F()`), Patched, "v2 dep2")
			step(t, s, "a new import", map[string]string{"main.go": serve("\t\"strings\"\n\n\t\"example.com/dep\"\n", `"v3", strings.ToUpper(dep.F())`, "")}, Patched, "v3 DEP2")
			for f, want := range files {
				if got, _ := os.ReadFile(filepath.Join(s.dir, f)); strings.HasSuffix(f, ".mod") && string(got) != want {
					t.Errorf("%s was changed:\n%s", f, got)
				}
			}
		})
	}
}

func TestFlagMod(t *testing.T) {
	with := map[string]string{"main.go": serve("\t\"example.com/dep\"\n", `"v2", dep.F()`, "")}
	without := func(goLine string) map[string]string {
		return map[string]string{"main.go": serve("", `"v1"`, ""), "go.mod": depMod(goLine, "dep1", false),
			"dep1/go.mod": "module example.com/dep\n", "dep1/dep.go": dep("dep1")}
	}
	for name, goLine := range goLines {
		t.Run(name, func(t *testing.T) {
			s := startFlags(t, without(goLine), "-mod=mod")
			step(t, s, "a new requirement", with, Restart, "v2 dep1")
			if !strings.Contains(s.Log(), "go.mod changed") {
				t.Errorf("no reason:\n%s", s.Log())
			}
			if mod, _ := os.ReadFile(filepath.Join(s.dir, "go.mod")); !strings.Contains(string(mod), "example.com/dep v0.0.0") {
				t.Errorf("go.mod was not completed, as go build -mod=mod does:\n%s", mod)
			}
			step(t, s, "a patch", map[string]string{"main.go": strings.Replace(with["main.go"], "v2", "v3", 1)}, Patched, "v3 dep1")
		})
		for _, flags := range [][]string{nil, {"-mod=readonly"}} {
			t.Run(name+" "+strings.Join(flags, " "), func(t *testing.T) {
				s := startFlags(t, without(goLine), flags...)
				save(t, s, with)
				if v, d := s.Verdict(); v != Refused {
					t.Fatalf("a requirement that go.mod lacks: %s %s", v, d)
				}
				if mod, _ := os.ReadFile(filepath.Join(s.dir, "go.mod")); string(mod) != depMod(goLine, "dep1", false) {
					t.Errorf("go.mod was changed:\n%s", mod)
				}
				step(t, s, "a patch", map[string]string{"main.go": serve("", `"v3"`, "")}, Patched, "v3")
			})
		}
	}
	t.Run("vendor", func(t *testing.T) {
		files := without("1.25")
		files["main.go"], files["go.mod"] = with["main.go"], depMod("1.25", "dep1", true)
		files["vendor/modules.txt"] = "# example.com/dep v0.0.0-00010101000000-000000000000 => ./dep1\n## explicit\nexample.com/dep\n# example.com/dep => ./dep1\n"
		files["vendor/example.com/dep/dep.go"] = dep("vendored")
		s := startFlags(t, files, "-mod=vendor")
		if b := s.Body("/"); b != "v2 vendored\n" {
			t.Fatalf("before any patch: %q", b)
		}
		step(t, s, "a patch", map[string]string{"main.go": strings.Replace(with["main.go"], "v2", "v3", 1)}, Patched, "v3 vendored")
		s.stop()
		addr := freeAddr(t)
		s = StartFlags(t, s.dir, ".", addr, []string{"-mod", "readonly"}, addr)
		if b := s.Body("/"); b != "v3 dep1\n" {
			t.Fatalf("without the vendor folder: %q", b)
		}
		step(t, s, "a patch", with, Patched, "v2 dep1")
	})
}

func TestFlagOverlay(t *testing.T) {
	for name, goLine := range goLines {
		t.Run(name, func(t *testing.T) {
			dir, away := t.TempDir(), t.TempDir()
			prog := func(value string) string {
				return serve("\t_ \"embed\"\n\t\"runtime\"\n\n\t\"example.com/app/extra\"\n", value+", text, extra.F(), where()", `
//go:embed text.txt
var text string

func where() string { _, f, _, _ := runtime.Caller(0); return f }
`)
			}
			writeFiles(t, dir, map[string]string{
				"go.mod":   "module example.com/app\n\ngo " + goLine + "\n",
				"main.go":  "package main\n\nfunc main() { panic(\"replaced\") }\n",
				"gone.go":  "package main\n\nthis is no Go\n",
				"text.txt": "on disk",
			})
			extra := func(v string) string { return "package extra\n\nfunc F() string { return \"" + v + "\" }\n" }
			writeFiles(t, away, map[string]string{"m.txt": prog(`"v1"`), "t.txt": "overlaid", "extra.go": extra("x1"), "other.go": extra("other")})
			overlay := func(extra string) string {
				data, _ := json.Marshal(map[string]any{"Replace": map[string]string{
					filepath.Join(dir, "main.go"):           filepath.Join(away, "m.txt"),
					filepath.Join(dir, "gone.go"):           "",
					filepath.Join(dir, "text.txt"):          filepath.Join(away, "t.txt"),
					filepath.Join(dir, "extra", "extra.go"): filepath.Join(away, extra),
				}})
				return string(data)
			}
			writeFiles(t, away, map[string]string{"overlay.json": overlay("extra.go")})
			addr := freeAddr(t)
			s := StartFlags(t, dir, ".", addr, []string{"-overlay", filepath.Join(away, "overlay.json")}, addr)
			main := filepath.Join(dir, "main.go")
			main = filepath.ToSlash(main)
			if b := s.Body("/"); b != "v1 overlaid x1 "+main+"\n" {
				t.Fatalf("before any patch: %q", b)
			}
			s.dir = away
			step(t, s, "a file that replaces one", map[string]string{"m.txt": prog(`"v2"`)}, Patched, "v2 overlaid x1 "+main)
			step(t, s, "a package that is only in the overlay", map[string]string{"extra.go": extra("x2")}, Patched, "v2 overlaid x2 "+main)
			step(t, s, "an embedded file", map[string]string{"t.txt": "again"}, Restart, "v2 again x2 "+main)
			step(t, s, "the overlay", map[string]string{"overlay.json": overlay("other.go")}, Restart, "v2 again other "+main)
			if !strings.Contains(s.Log(), "overlay changed: ") {
				t.Errorf("no reason:\n%s", s.Log())
			}
			step(t, s, "a file that it names now", map[string]string{"other.go": extra("other2")}, Patched, "v2 again other2 "+main)
			save(t, s, map[string]string{"m.txt": strings.Replace(prog(`"v3"`), "text, ", "txet, ", 1)})
			if v, d := s.Verdict(); v != Refused {
				t.Fatalf("a mistake: %s %s", v, d)
			}
			if _, ok := s.Wait(regexp.MustCompile(`m\.txt:\d+:\d+: undefined: txet`), 5*time.Second); !ok {
				t.Errorf("no compile error with the path of the file to edit:\n%s", s.Log())
			}
		})
	}
}

// TestFlagsOfOutput has the flags that change what go build prints or leaves
// behind, and where hgo runs.
func TestFlagsOfOutput(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	prog := func(value string) map[string]string {
		return map[string]string{"app/main.go": serve("\t\"path/filepath\"\n\t\"runtime/debug\"\n", value+", info()", `
func info() string {
	wd, _ := os.Getwd()
	b, _ := debug.ReadBuildInfo()
	vcs := false
	for _, s := range b.Settings {
		vcs = vcs || s.Key == "vcs"
	}
	return fmt.Sprint(filepath.Base(wd), " ", vcs, " ", os.Getenv("GOFLAGS"), " ", filepath.Base(os.Args[0]))
}
`)}
	}
	files := prog(`"v1"`)
	files["app/go.mod"] = "module example.com/app\n\ngo 1.25\n"
	writeFiles(t, dir, files)
	vcs := run(dir, "git", "init", "-q") == nil &&
		run(dir, "git", "add", ".") == nil && run(dir, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "t") == nil
	bin := filepath.Join(out, "prog"+exe)
	const goflags = "-x -modcacherw -count=1"
	t.Setenv("GOFLAGS", goflags)
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-C", "app", "-o", bin, "-work", "-p=1", "-installsuffix=x", "-pkgdir=" + filepath.Join(out, "pkg")}, addr)
	page := func(v string, stamped bool) string {
		if !stamped {
			return v + " app false " + goflags + " prog" + exe
		}
		return v + " app true " + goflags + " prog" + exe
	}
	if b := s.Body("/"); b != page("v1", vcs)+"\n" {
		t.Fatalf("before any patch: %q, want %q", b, page("v1", vcs))
	}
	m := regexp.MustCompile(`(?m)^WORK=(.*hotgraft-\d+)$`).FindStringSubmatch(s.Log())
	if m == nil {
		t.Fatalf("-work printed no folder:\n%s", s.Log())
	}
	t.Cleanup(func() { os.RemoveAll(m[1]) })
	built := s.Log()
	if !regexp.MustCompile(`(?m)^example.com/app$`).MatchString(built) || !strings.Contains(built, "/link") {
		t.Error("-v and -x: the output has no package names, or no link command")
	}
	s.dir = dir
	step(t, s, "a patch", prog(`"v2"`), Patched, page("v2", vcs))
	log := strings.TrimPrefix(s.Log(), built)
	if !regexp.MustCompile(`(?m)^\S*go\S* tool compile .*-p main .*main\.go$`).MatchString(log) {
		t.Errorf("-x: no command for the patch:\n%s", log)
	}
	if left, _ := filepath.Glob(filepath.Join(m[1], "patch-*", "pkg-*", "*.o")); len(left) != 1 {
		t.Errorf("-work: the objects of the patch are %q", left)
	}
	s.stop()
	if fi, err := os.Stat(bin); err != nil || fi.Size() < 1<<20 {
		t.Errorf("-o left no program: %v, %v", fi, err)
	}
	if _, err := os.Stat(m[1]); err != nil {
		t.Errorf("-work: %v", err)
	}
	if !vcs {
		return
	}
	// Into a folder, without version control information: git fails, as it does
	// in a container if the module belongs to another user.
	if err := os.Remove(filepath.Join(dir, ".git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", goflags+" -buildvcs=false -v")
	addr = freeAddr(t)
	s = StartFlags(t, filepath.Join(dir, "app"), ".", addr, []string{"-o", out + string(filepath.Separator)}, addr)
	s.dir = dir
	if b, want := s.Body("/"), "v2 app false "+goflags+" -buildvcs=false -v app"+exe+"\n"; b != want {
		t.Errorf("-buildvcs=false: %q, want %q", b, want)
	}
	step(t, s, "a patch", prog(`"v3"`), Patched, "v3 app false "+goflags+" -buildvcs=false -v app"+exe)
}

// TestFlagDebug: -gcflags='-N -l' is -debug, for the build and for patches.
func TestFlagDebug(t *testing.T) {
	prog := func(v string) map[string]string {
		return map[string]string{
			"main.go": serve("\t\"runtime/debug\"\n\n\t\"example.com/app/lib\"\n", "gcflags(), lib.F(2)()", `
func gcflags() string {
	info, _ := debug.ReadBuildInfo()
	for _, s := range info.Settings {
		if s.Key == "-gcflags" {
			return s.Value
		}
	}
	return "none"
}
`),
			"lib/lib.go": "package lib\n\nfunc F(x int) func() int {\n\ty := x * " + v + "\n\treturn func() int { return y + G(x) }\n}\n\nfunc G(x int) int { z := x; return z * z }\n",
		}
	}
	for _, tc := range []struct {
		name, goflags string
		flags         []string
		debug         bool
	}{
		{"-debug", "", []string{"-debug"}, true},
		{"-gcflags", "", []string{"-gcflags=-N -l"}, true},
		{"GOFLAGS", "'-gcflags=all=-N -l' -ldflags=-w", nil, true},
		{"GOFLAGS overridden", "'-gcflags=all=-N -l'", []string{"-debug=false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			s := startFlags(t, prog("1"), append(tc.flags, "-x")...)
			flags := "all=-l -d=zerocopy=0 -d=wrapglobalmapctl=1"
			if tc.debug {
				flags = "all=-N -l -d=zerocopy=0 -d=wrapglobalmapctl=1"
			}
			if b := s.Body("/"); b != flags+" 6\n" {
				t.Fatalf("before any patch: %q", b)
			}
			built := s.Log()
			if w := strings.Contains(built, "-w is ignored"); w != strings.Contains(tc.goflags, "-w") {
				t.Errorf("warning about -w: %v", w)
			}
			step(t, s, "a patch", prog("3"), Patched, flags+" 10")
			log := strings.TrimPrefix(s.Log(), built)
			if !strings.Contains(log, "patched lib.F ·") {
				t.Errorf("other functions than lib.F were patched:\n%s", log)
			}
			if m := regexp.MustCompile(`(?m)^\S*go\S* tool compile .*lib\.go$`).FindString(log); m == "" || strings.Contains(m, " -N ") != tc.debug {
				t.Errorf("the patch was compiled with %q", m)
			}
		})
	}
}

// TestFlagA: -a compiles everything anew, but once, not for each restart.
func TestFlagA(t *testing.T) {
	s := startFlags(t, map[string]string{"main.go": serve("", `"v1"`, "")}, "-a")
	compiled := func(log string) bool { return regexp.MustCompile(`(?m)^runtime$`).MatchString(log) }
	first := s.Log()
	if !compiled(first) {
		t.Error("package runtime was not compiled")
	}
	step(t, s, "a patch", map[string]string{"main.go": serve("", `"v2"`, "")}, Patched, "v2")
	step(t, s, "a restart", map[string]string{"main.go": serve("", `"v3"`, "func init() { println(1) }\n")}, Restart, "v3")
	if compiled(strings.TrimPrefix(s.Log(), first)) {
		t.Error("the restart compiled package runtime again")
	}
}

// TestGoSettings has what go env -w sets: the compiler that hgo runs has to
// follow it as well.
func TestGoSettings(t *testing.T) {
	decls := `
func info() string {
	b, _ := debug.ReadBuildInfo()
	for _, s := range b.Settings {
		if s.Key == "GOAMD64" || s.Key == "GOARM64" || s.Key == "GOEXPERIMENT" {
			out += s.Key + "=" + s.Value + " "
		}
	}
	return out + tagged + fmt.Sprint(" ", level(3), " ", bits.TrailingZeros64(uint64(len(out))<<3), " ", math.FMA(2, 3, float64(len(out))) > 6)
}
`
	prog := func(value string) map[string]string {
		return map[string]string{"main.go": serve("\t\"math\"\n\t\"math/bits\"\n\t\"runtime/debug\"\n", value+", info()", strings.Replace(decls, "\n\tb, ", "\n\tout := \"\"\n\tb, ", 1))}
	}
	level, arch := map[string]string{"amd64": "v3", "arm64": "v8.1"}[runtime.GOARCH], strings.ToUpper(runtime.GOARCH)
	if runtime.GOARCH == "amd64" && runtime.GOOS == "linux" {
		if cpu, err := os.ReadFile("/proc/cpuinfo"); err == nil && !strings.Contains(string(cpu), " bmi2 ") {
			level = "v1"
		}
	}
	files := prog(`"v1"`)
	files["on.go"] = "//go:build goexperiment.jsonv2\n\npackage main\n\nconst tagged = \"jsonv2\"\n"
	files["off.go"] = "//go:build !goexperiment.jsonv2\n\npackage main\n\nconst tagged = \"no jsonv2\"\n"
	files["level.go"] = "package main\n\nfunc level(x int) int\n"
	files["level_amd64.s"] = "#include \"textflag.h\"\n\n#ifdef GOAMD64_v3\n#define N 3\n#else\n#define N 1\n#endif\n\nTEXT ·level(SB), NOSPLIT, $0-16\n\tMOVQ x+0(FP), AX\n\tADDQ $N, AX\n\tMOVQ AX, ret+8(FP)\n\tRET\n"
	files["level_arm64.s"] = "#include \"textflag.h\"\n\n#ifdef GOARM64_LSE\n#define N 3\n#else\n#define N 1\n#endif\n\nTEXT ·level(SB), NOSPLIT, $0-16\n\tMOVD x+0(FP), R0\n\tADD $N, R0\n\tMOVD R0, ret+8(FP)\n\tRET\n"
	settings := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(settings, []byte("GO"+arch+"="+level+"\nGOEXPERIMENT=jsonv2\nGOFLAGS=-trimpath\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", settings)
	s := startFlags(t, files)
	n := "6"
	if level == "v1" {
		n = "4"
	}
	page := s.Body("/")
	if !strings.HasPrefix(page, "v1 ") || !strings.Contains(page, "GO"+arch+"="+level) || !strings.Contains(page, "GOEXPERIMENT=jsonv2") ||
		!strings.Contains(page, " jsonv2 "+n+" ") {
		t.Fatalf("before any patch: %q", page)
	}
	step(t, s, "a patch", prog(`"v2"`), Patched, strings.TrimSpace("v2 "+strings.TrimPrefix(page, "v1 ")))
	step(t, s, "a file selected by the experiment", map[string]string{"on.go": strings.Replace(files["on.go"], `"jsonv2"`, `"JSONv2"`, 1)}, Patched,
		strings.TrimSpace("v2 "+strings.Replace(strings.TrimPrefix(page, "v1 "), " jsonv2 ", " JSONv2 ", 1)))
}

// TestFlagsRefused: what hgo cannot do, it says.
func TestFlagsRefused(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": "package main\n\nfunc main() {}\n"})
	for _, tc := range []struct{ flag, want string }{
		{"-n", "-n is not supported"},
		{"-race", "-race is not supported"},
		{"-msan", "-msan is not supported"},
		{"-asan", "-asan is not supported"},
		{"-cover", "-cover is not supported"},
		{"-covermode=atomic", "-covermode=atomic is not supported"},
		{"-coverpkg=./...", "-coverpkg=./... is not supported"},
		{"-asmflags=-S", "-asmflags=-S is not supported"},
		{"-gcflags=all=-N -m", "-gcflags=all=-N -m is not supported"},
		{"-gcflags=-m", "-gcflags=-m is not supported"},
		{"-buildmode=c-shared", "-buildmode=c-shared is not supported"},
		{"-buildmode=plugin", "-buildmode=plugin is not supported"},
		{"-linkshared", "-linkshared is not supported"},
		{"-compiler=gccgo", "-compiler=gccgo is not supported"},
		{"-gccgoflags=-O2", "-gccgoflags=-O2 is not supported"},
		{"-pgo=auto", "-pgo=auto is not supported"},
		{"-toolexec=time", "-toolexec=time is not supported"},
		{"-exec=time", "-exec=time is not supported"},
		{"-ldflags=./...=-w", "leave out the pattern ./..."},
		{"-ldflags=-race", "-race in -ldflags is not supported"},
		{"-ldflags=-w '-X", "-ldflags: unterminated"},
		{"-ldflags=w", "-ldflags: missing =<value>"},
		{"-mod=none", "-mod=none not supported"},
		{"-modfile=none.mod", "none.mod"},
		{"-overlay=none.json", "-overlay: "},
		{"-p=0", "-p must be a positive integer"},
		{"-buildvcs=maybe", "maybe"},
		{"-trimpath=maybe", "maybe"},
		{"-C=none", "none"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			if out := hgoFails(t, dir, nil, tc.flag, "."); !strings.Contains(out, tc.want) || strings.Contains(out, "watching") {
				t.Errorf("want %q:\n%s", tc.want, out)
			}
			if strings.HasPrefix(tc.flag, "-gcflags") && !strings.Contains(hgoFails(t, dir, nil, tc.flag, "."), "for a debugger, use -debug") {
				t.Error("the message does not name -debug")
			}
			want := tc.want
			if strings.HasSuffix(want, " is not supported") && !strings.Contains(want, "ldflags") {
				want = "GOFLAGS has " + strings.TrimSuffix(want, " is not supported")
			}
			if tc.flag == "-C=none" {
				want = "invalid value \"none\" for flag -C (from $GOFLAGS)"
				if runtime.GOOS == "windows" { // as the go command writes it there
					want = strings.Replace(want, "$GOFLAGS", "%GOFLAGS%", 1)
				}
			}
			if out := hgoFails(t, dir, []string{`GOFLAGS="` + tc.flag + `"`}, "."); !strings.Contains(out, want) || strings.Contains(out, "watching") {
				t.Errorf("in GOFLAGS: want %q:\n%s", want, out)
			}
		})
	}
	for _, tc := range []struct{ goflags, want string }{
		{"-json", "GOFLAGS has -json"},
		{"-nonsense", "unknown flag -nonsense"},
		{"-tags", "flag needs an argument: -tags"},
		{"nonsense", `non-flag "nonsense"`},
		{"'-tags=x", "unterminated"},
	} {
		if out := hgoFails(t, dir, []string{"GOFLAGS=" + tc.goflags}, "."); !strings.Contains(out, tc.want) {
			t.Errorf("GOFLAGS=%s: want %q:\n%s", tc.goflags, tc.want, out)
		}
	}
	// These say what hgo does anyway.
	for _, flag := range []string{"-race=false", "-n=false", "-gcflags=all=-l", "-compiler=gc", "-pgo=off", "-buildmode=default", "-cover=0"} {
		c := exec.Command(hgo(t), "run", "-go", goBin(), flag, ".")
		c.Dir, c.Env = dir, env()
		if out, _ := c.CombinedOutput(); !strings.Contains(string(out), "building") {
			t.Errorf("%s was refused:\n%s", flag, out)
		}
	}
}

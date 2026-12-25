package main

import (
	"flag"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// readFlags parses args as hgo run does, with that GOFLAGS.
func readFlags(t *testing.T, goflags string, args ...string) (*buildFlags, error) {
	t.Helper()
	t.Setenv("GOFLAGS", goflags)
	t.Cleanup(func() { userGoflags.hidden = false })
	userGoflags.hidden = false
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := newBuildFlags(fs)
	fs.BoolVar(&f.debug, "debug", false, "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	f.debugGiven = given(fs, "debug")
	return f, f.read("go")
}

// Every flag that the go command lists is known here, so that none is ignored.
func TestAllBuildFlags(t *testing.T) {
	known := map[string]bool{"C": true}
	for _, k := range slices.Concat(goBuildFlags, goflagsOnly) {
		if known[k.name] {
			t.Errorf("-%s is there twice", k.name)
		}
		known[k.name] = true
		if (k.use == refused) != (k.why != "") {
			t.Errorf("-%s: refused %v, reason %q", k.name, k.use == refused, k.why)
		}
	}
	help := ""
	for _, topic := range []string{"build", "run"} {
		out, err := exec.Command("go", "help", topic).Output()
		if err != nil {
			t.Fatal(err)
		}
		help += string(out)
	}
	found := regexp.MustCompile(`(?m)^\t-([a-zA-Z]+)( |$)`).FindAllStringSubmatch(help, -1)
	if len(found) < 25 {
		t.Fatalf("only %d flags in go help build", len(found))
	}
	for _, m := range append(found, []string{"", "o"}, []string{"", "exec"}) {
		if !known[m[1]] {
			t.Errorf("-%s of go build is not known", m[1])
		}
	}
	// The usage names what works; of -gcflags, one value does.
	for _, k := range goBuildFlags {
		if named := regexp.MustCompile(`-` + k.name + `\b`).MatchString(buildFlagUsage); named == (k.use == refused && k.name != "gcflags") {
			t.Errorf("-%s: refused %v, in the usage %v", k.name, k.use == refused, named)
		}
	}
}

func TestReadBuildFlags(t *testing.T) {
	type result struct {
		common, first, later []string
		ldflags              string
		linked               []string
	}
	const pgo, own = "-pgo=off", "-checklinkname=0 -s=false"
	for _, tc := range []struct {
		name, goflags string
		args          []string
		want          result
	}{
		{"none", "", nil, result{ldflags: own}},
		{"command line", "", []string{"-tags", "a,b", "-trimpath", "-a", "-x", "-buildvcs=auto", "-p", "3"},
			result{common: []string{"-p=3", "-tags=a,b", "-trimpath=true"}, first: []string{"-buildvcs=auto", "-x=true", "-a"}, later: []string{"-buildvcs=auto", "-x=true"}, ldflags: own}},
		{"GOFLAGS", "-tags=a,b --trimpath -v=1 '-ldflags=-X \"main.a=b c\" -X=a.b/c.d.E=f' -count=1", nil,
			result{common: []string{"-tags=a,b", "-trimpath=true"}, first: []string{"-v=true"}, ldflags: `-X "main.a=b c" -X=a.b/c.d.E=f ` + own, linked: []string{"main.a", "a.b/c%2ed.E"}}},
		{"the command line counts", "-tags=a -race -trimpath -ldflags=-X=main.a=1 -gcflags=-l", []string{"-tags=b", "-race=false", "-trimpath=0", "-ldflags", "all=-w"},
			result{common: []string{"-tags=b", "-trimpath=false"}, ldflags: "all=-w " + own}},
		{"the last counts", "-tags=a -tags=b -mod=vendor -mod=mod", nil, result{common: []string{"-tags=b"}, ldflags: own}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := readFlags(t, tc.goflags, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want.later == nil {
				tc.want.later = tc.want.first
			}
			for _, c := range []struct {
				name      string
				got, want []string
			}{
				{"common", f.common(), tc.want.common}, {"first build", f.building(true), tc.want.first}, {"later builds", f.building(false), tc.want.later},
				{"ldflags", []string{f.ldflags()}, []string{"-ldflags=" + tc.want.ldflags}}, {"variables", f.forPatches().LinkVars, tc.want.linked},
			} {
				if !slices.Equal(c.got, c.want) {
					t.Errorf("%s: got %q, want %q", c.name, c.got, c.want)
				}
			}
			if got := os.Getenv("GOFLAGS"); got != pgo {
				t.Errorf("GOFLAGS is %q for go commands, want %q", got, pgo)
			}
			user := ""
			for _, kv := range userEnv(exec.Command("go")) {
				if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
					user += v
				}
			}
			if user != tc.goflags {
				t.Errorf("GOFLAGS is %q for the program, want %q", user, tc.goflags)
			}
		})
	}
}

// -gcflags='-N -l' is what people type for a debugger. The last value for a
// package counts, and the command line before GOFLAGS.
func TestDebugFlags(t *testing.T) {
	for _, tc := range []struct {
		goflags string
		args    []string
		want    bool
	}{
		{"", nil, false},
		{"", []string{"-debug"}, true},
		{"", []string{"-gcflags=-N -l"}, true},
		{"", []string{"-gcflags", "all=-l --N"}, true},
		{"", []string{"-gcflags=./...=-N"}, true},
		{"", []string{"-gcflags=-l"}, false},
		{"", []string{"-gcflags=all=-N", "-gcflags=all=-l"}, false},
		{"", []string{"-gcflags=all=-N", "-gcflags=-l"}, true}, // other packages
		{"'-gcflags=all=-N -l'", nil, true},
		{"'-gcflags=all=-N -l'", []string{"-gcflags=all="}, false},
		{"-gcflags=-N", []string{"-gcflags="}, false},
		{"'-gcflags=all=-N -l'", []string{"-debug=false"}, false},
		{"", []string{"-debug=false", "-gcflags=-N"}, true},
		{"'-gcflags=all=-N -l' -ldflags=-w", []string{"-debug"}, true},
	} {
		f, err := readFlags(t, tc.goflags, tc.args...)
		if err != nil {
			t.Errorf("GOFLAGS=%s %q: %v", tc.goflags, tc.args, err)
			continue
		}
		gc, ld := build.DevGCFlags, "-checklinkname=0 -s=false"
		if tc.want {
			gc, ld = "-N "+gc, ld+" -w=false"
		}
		if v := f.values["ldflags"]; v != "" {
			ld = v + " " + ld // the last of several counts
		}
		if f.debug != tc.want || f.gcflags() != gc || f.ldflags() != "-ldflags="+ld {
			t.Errorf("GOFLAGS=%s %q: debug %v, %q, %q", tc.goflags, tc.args, f.debug, f.gcflags(), f.ldflags())
		}
	}
}

// A command in another folder has that in PWD: a go command it runs would
// otherwise not find its way through symbolic links.
func TestUserEnvDir(t *testing.T) {
	c := exec.Command("go")
	c.Dir = t.TempDir()
	pwd := ""
	for _, kv := range userEnv(c) {
		if v, ok := strings.CutPrefix(kv, "PWD="); ok {
			pwd = v
		}
	}
	if pwd != c.Dir && runtime.GOOS != "windows" {
		t.Errorf("PWD is %q, want %q", pwd, c.Dir)
	}
}

func TestReadBuildFlagsPaths(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub", "go.mod"), "module x\n")
	write(t, filepath.Join(dir, "out", "x"), "")
	t.Chdir(dir)
	f, err := readFlags(t, "-modfile=a.mod", "-C", "sub", "-overlay=o.json", "-o", "../out", "-mod=mod")
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if wd, _ := os.Getwd(); wd != sub {
		t.Errorf("the folder is %s, want %s", wd, sub)
	}
	if got, want := f.devOptions().flags(), []string{"-mod=mod", "-modfile=" + filepath.Join(sub, "a.mod"), "-overlay=" + filepath.Join(sub, "o.json")}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	name := "prog" + exeSuffix()
	sep := string(filepath.Separator)
	for o, want := range map[string]string{
		"":                filepath.Join("tmp", "bin", name),
		"../out":          filepath.Join(dir, "out", name),
		"p":               filepath.Join(sub, "p"),
		"new" + sep:       filepath.Join(sub, "new", name),
		"../out/x":        filepath.Join(dir, "out", "x"),
		dir + sep + "abs": filepath.Join(dir, "abs"),
	} {
		f.values["o"] = o
		if got, err := f.output("tmp", filepath.Join(dir, "prog")); err != nil || got != want {
			t.Errorf("-o %q: %q, %v, want %q", o, got, err, want)
		}
	}
}

func TestOnlyNL(t *testing.T) {
	for v, want := range map[string]bool{"": true, "-l": true, "all=-l": true, "all=--l -l": true, "all=-l=4": false, "all=-N -l": true, "-N": true, "-N -m": false, "-m": false, "x": false} {
		if got := onlyNL(v); got != want {
			t.Errorf("onlyNL(%q) = %v", v, got)
		}
	}
}

func TestSplitQuoted(t *testing.T) {
	for s, want := range map[string][]string{
		"": nil, " a  b\tc\n": {"a", "b", "c"}, `'a b' "c 'd'" e'f`: {"a b", "c 'd'", "e'f"}, `''`: {""}, `-X="a b"`: {`-X="a`, `b"`},
	} {
		if got, err := splitQuoted(s); err != nil || !slices.Equal(got, want) {
			t.Errorf("splitQuoted(%q) = %q, %v, want %q", s, got, err, want)
		}
	}
	if _, err := splitQuoted(`a "b`); err == nil {
		t.Error("no error for a quote that is not closed")
	}
}

// A watcher sees the folders as an overlay makes them.
func TestWatchOverlay(t *testing.T) {
	t.Cleanup(func() { build.SetOverlay(nil) })
	dir, away := t.TempDir(), t.TempDir()
	write(t, filepath.Join(dir, "a.go"), "package a\n")
	write(t, filepath.Join(away, "b.txt"), "package a\n")
	file := filepath.Join(away, "overlay.json")
	r := &runner{dirs: []string{dir}}
	set := func(replace map[string]string) devOverlay {
		t.Helper()
		if err := writeOverlay(file, replace); err != nil {
			t.Fatal(err)
		}
		o := devOverlay{file: file}
		if err := r.readOverlay(&o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := set(map[string]string{filepath.Join(dir, "b.go"): filepath.Join(away, "b.txt")})
	if s := r.seen[dir]; !strings.Contains(s, "a.go") || !strings.Contains(s, "b.go") {
		t.Errorf("the state is %q", s)
	}
	if !maps.Equal(r.watch.snapshot(r.dirs), r.seen) || o.changed() {
		t.Error("a change without one")
	}
	write(t, filepath.Join(away, "b.txt"), "package a // edited\n")
	if now := r.watch.snapshot(r.dirs); now[dir] == r.seen[dir] || now[file] != r.seen[file] {
		t.Error("the file that replaces b.go was saved, and no change seen")
	}
	r.seen = r.watch.snapshot(r.dirs)
	if err := writeOverlay(file, nil); err != nil {
		t.Fatal(err)
	}
	if now := r.watch.snapshot(r.dirs); now[file] == r.seen[file] || !o.changed() {
		t.Error("the overlay was saved, and no change seen")
	}
	set(map[string]string{filepath.Join(dir, "a.go"): ""})
	if s := r.seen[dir]; strings.Contains(s, ".go") {
		t.Errorf("the state is %q", s)
	}
	write(t, file, "{")
	if err := r.readOverlay(&devOverlay{file: file}); err == nil {
		t.Error("no error for an overlay that is no JSON")
	}
}

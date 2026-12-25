package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// toolchain is what the programs depend on in the Go that builds them.
type toolchain struct {
	goroot  string
	version string          // of the language: go1.27
	tags    map[string]bool // build tags that are set
}

func newToolchain(goBin string) (toolchain, error) {
	c := exec.Command(goBin, "list", "-f", `{{with context}}{{.GOROOT}}{{range .ReleaseTags}}
{{.}}{{end}}{{range .ToolTags}}
{{.}}{{end}}{{end}}`, "unsafe")
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil {
		return toolchain{}, fmt.Errorf("%s: %w", strings.Join(c.Args[:2], " "), err)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r", "")), "\n")
	tc := toolchain{goroot: lines[0], tags: map[string]bool{
		runtime.GOOS: true, runtime.GOARCH: true, "unix": runtime.GOOS != "windows",
		"gc": true, "cgo": true, "test_run": true, // set by Go's own runner
	}}
	for _, tag := range lines[1:] {
		tc.tags[tag] = true
		if strings.HasPrefix(tag, "go1.") { // the last is the newest
			tc.version = tag
		}
	}
	return tc, nil
}

// program is one of $GOROOT/test.
type program struct {
	name  string // chan/sieve1.go
	src   string
	more  map[string]string // its other files, by name
	flags []string          // for go build
	env   []string
	args  []string
}

// findPrograms returns the programs that Go's own runner would start with go
// run, sorted by name. Those that use cgo are left out: hgo always restarts
// them.
func findPrograms(dir string, tags map[string]bool) ([]program, error) {
	var list []program
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case e.IsDir() && strings.HasSuffix(path, ".dir"): // packages of other tests
			return filepath.SkipDir
		case e.IsDir() || !strings.HasSuffix(path, ".go"):
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		recipe, ok := header(string(src), tags)
		if !ok || len(recipe) == 0 || recipe[0] != "run" || bytes.Contains(src, []byte("import \"C\"")) {
			return nil
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		p := program{name: filepath.ToSlash(name), src: string(src), more: map[string]string{}}
		for args := recipe[1:]; len(args) > 0; args = args[1:] {
			switch arg := args[0]; {
			case arg == "-goexperiment" && len(args) > 1:
				p.env = append(p.env, "GOEXPERIMENT="+args[1])
				args = args[1:]
			case strings.HasPrefix(arg, "-") && len(p.args) == 0:
				p.flags = append(p.flags, arg)
			case strings.HasSuffix(arg, ".go") && len(p.args) == 0:
				more, err := os.ReadFile(filepath.Join(filepath.Dir(path), arg))
				if err != nil {
					return err
				}
				p.more[arg] = string(more)
			default:
				p.args = append(p.args, arg)
			}
		}
		list = append(list, p)
		return nil
	})
	slices.SortFunc(list, func(a, b program) int { return strings.Compare(a.name, b.name) })
	return list, err
}

// words are separated by spaces that are not in quotes.
var words = regexp.MustCompile(`(?:[^\s'"]|'[^']*'|"[^"]*")+`)

// header returns what the comment at the start of a program says about running
// it, such as run -gcflags=-l, and whether its build tags allow that here.
func header(src string, tags map[string]bool) (recipe []string, ok bool) {
	for line := range strings.Lines(src) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if constraint.IsGoBuild(line) {
			x, err := constraint.Parse(line)
			if err != nil || !x.Eval(func(tag string) bool { return tags[tag] }) {
				return nil, false
			}
		} else if len(recipe) == 0 && !constraint.IsPlusBuild(line) { // the first line with text counts
			for _, w := range words.FindAllString(strings.TrimPrefix(line, "//"), -1) {
				recipe = append(recipe, strings.NewReplacer("'", "", `"`, "").Replace(w))
			}
		}
	}
	return recipe, true
}

// part returns the programs of a shard, 1/4 for the first of four. It takes
// every fourth, since programs of one folder take about the same time.
func part(list []program, shard string) ([]program, error) {
	first, count, _ := strings.Cut(shard, "/")
	i, err1 := strconv.Atoi(first)
	n, err2 := strconv.Atoi(count)
	if err1 != nil || err2 != nil || i < 1 || i > n {
		return nil, fmt.Errorf("-shard %s: it is I/N with I from 1 to N, such as 1/4", shard)
	}
	var out []program
	for k := i - 1; k < len(list); k += n {
		out = append(out, list[k])
	}
	return out, nil
}

// versions are what is made of a program. Its main function has nothing but a
// call of testdata/host.go, and what was in it is in main_. So main, which waits
// for the save and still runs after it, is the same in all versions. All code
// stays in its line, for tracebacks.
type versions struct {
	empty string // before the save with new: an empty main_ and nothing else
	all   string // before the save with all: every function reports if it runs after it
	saved string // and what a fresh start runs
}

// instrument makes the versions of a program.
func instrument(src string) (versions, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return versions{}, err
	}
	const (
		importHost = `; import host_ "example.com/app/host"`
		main       = "func main() { host_.Main(main_) }; func main_() {"
	)
	var empty string
	var all, saved strings.Builder
	end := 0
	copyTo := func(p token.Pos) {
		to := fset.PositionFor(p, false).Offset
		all.WriteString(src[end:to])
		saved.WriteString(src[end:to])
		end = to
	}
	copyTo(f.Name.End())
	all.WriteString(importHost)
	saved.WriteString(importHost)
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv == nil && fn.Name.Name == "init" { // a changed init restarts, as it should
			continue
		}
		line := fset.PositionFor(fn.Body.Lbrace, false).Line // whatever a //line comment says
		if fn.Recv == nil && fn.Name.Name == "main" {
			empty = "package main" + importHost + strings.Repeat("\n", line-1) + main + "}\n"
			copyTo(fn.Pos())
			all.WriteString(main)
			saved.WriteString(main)
			end = fset.PositionFor(fn.Body.Lbrace, false).Offset + 1
		} else {
			copyTo(fn.Body.Lbrace + 1)
		}
		fmt.Fprintf(&all, " host_.Old(%d);", line)
	}
	copyTo(f.FileEnd)
	if empty == "" {
		return versions{}, fmt.Errorf("it has no main function")
	}
	return versions{empty, all.String(), saved.String()}, nil
}

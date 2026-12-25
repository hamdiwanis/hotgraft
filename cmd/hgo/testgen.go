package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	gobuild "go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// testPackage is a package under test, and the program that hgo test makes of
// it. go test compiles the package a second time, with its test files, and
// links that with a main package it generates. hgo has go build do the same:
// an overlay shows the test files under names that are not those of tests, as a
// part of the package, those of the external test package in a folder of its
// own, and a generated main package that imports both. To the rest of hgo it
// is a program like any other, and a save of a test file is one of a package
// of that program.
//
// Nothing of this is ever written to the user's folders.
type testPackage struct {
	dir, path, name string // of the package under test
	module          string
	ctx             gobuild.Context // which files belong to it
	goBin           string
	flags           []string // for go list, as the user gave them

	work     string            // where the files of the overlay are
	file     string            // the overlay, for go commands
	std      map[string]string // the part of the overlay for package testing
	replace  map[string]string // all of it
	extDir   string            // the folder of the external test package, only in the overlay
	mainDir  string            // that of the program
	embedded map[string]string // what the external tests embed; nil if they don't
	folders  string            // the state of the folders of these files
	look     testFiles
}

// overlaid begins the names that test files have in the overlay. The go command
// sorts a package's files by name, and has the test files last. An underscore
// in it would make a constraint of what follows.
const overlaid = "zzzhgo"

// findTestPackage asks the go command about the package in dir.
func findTestPackage(goBin, dir, work string, flags []string) (*testPackage, error) {
	const sep = "\x1f"
	out, err := goOutput(goBin, dir, nil, append(append([]string{"list"}, flags...), "-f",
		strings.Join([]string{"{{.Dir}}", "{{.ImportPath}}", "{{.Name}}", "{{with .Module}}{{if .Main}}{{.Path}}{{end}}{{end}}",
			"{{with context}}{{.GOROOT}}", "{{.GOOS}}", "{{.GOARCH}}", "{{.Compiler}}", "{{.CgoEnabled}}",
			"{{join .BuildTags `,`}}", "{{join .ToolTags `,`}}", "{{join .ReleaseTags `,`}}{{end}}"}, sep), ".")...)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), sep)
	if len(f) != 12 {
		return nil, fmt.Errorf("unexpected go list output %q", out)
	}
	if f[3] == "" {
		return nil, fmt.Errorf("%s is not in a module that you work on (the main module, or one of go.work)", f[1])
	}
	list := func(s string) []string { return strings.FieldsFunc(s, func(r rune) bool { return r == ',' }) }
	p := &testPackage{dir: f[0], path: f[1], name: f[2], module: f[3], goBin: goBin, flags: flags, work: filepath.Join(work, "tests")}
	p.ctx = gobuild.Default
	p.ctx.GOROOT, p.ctx.GOOS, p.ctx.GOARCH, p.ctx.Compiler, p.ctx.CgoEnabled = f[4], f[5], f[6], f[7], f[8] == "true"
	p.ctx.BuildTags, p.ctx.ToolTags, p.ctx.ReleaseTags = list(f[9]), list(f[10]), list(f[11])
	p.file = filepath.Join(p.work, "overlay.json")
	free := func(name string) string {
		for {
			if _, err := os.Stat(filepath.Join(p.dir, name)); err != nil {
				return filepath.Join(p.dir, name)
			}
			name += "x"
		}
	}
	p.extDir, p.mainDir = free(p.name+"_test"), free(path.Base(p.path)+".test")
	if p.name == "main" {
		p.mainDir = p.dir // nothing can import it
	}
	if err := os.MkdirAll(p.work, 0o700); err != nil {
		return nil, err
	}
	return p, p.replaceRun()
}

// overlayGo returns a go command whose package testing can be replaced, and the
// GOROOT of goBin in dir. It is goBin itself, unless its GOROOT is in the
// module cache: that is where the go command puts a toolchain that it
// downloads, and it refuses an overlay for files there. Then hgo's cache gets a
// link to the GOROOT, and hgo's go commands know it by that name. Nothing is
// written to the module cache, and as the go command leaves the place of the
// standard library out of its build IDs, what it has compiled already is used.
func overlayGo(goBin, dir, cache string) (bin, goroot string, err error) {
	out, err := goOutput(goBin, dir, nil, "env", "GOROOT", "GOMODCACHE")
	if err != nil {
		return "", "", err
	}
	goroot, modCache, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(out, "\r\n", "\n")), "\n")
	if rel, err := filepath.Rel(modCache, goroot); err != nil || !filepath.IsLocal(rel) {
		return goBin, goroot, nil
	}
	h := sha256.Sum256([]byte(goroot))
	link := filepath.Join(cache, "goroot-"+hex.EncodeToString(h[:8]))
	if to, err := os.Readlink(link); err != nil || filepath.Clean(to) != filepath.Clean(goroot) {
		_ = os.Remove(link)
		if err := linkFolder(goroot, link); err != nil {
			if to, again := os.Readlink(link); again != nil || filepath.Clean(to) != filepath.Clean(goroot) { // another hgo made it
				return "", "", fmt.Errorf("hgo test needs a link to %s, since go accepts no overlay for the module cache: %w (hgo test -fresh works without)", goroot, err)
			}
		}
	}
	hideVar("GOROOT", link)
	hideVar("GOTOOLCHAIN", "local") // it is the one that go.mod asks for
	return filepath.Join(link, "bin", "go"+exeSuffix()), goroot, nil
}

// testingRun is the method that hgo test has to have in its own hands.
const testingRun = "func (m *M) Run() (code int) {"

// testingFile is what hgo test adds to package testing.
const testingFile = `package testing

import (
	"os"
	"sync"

	"testing/internal/testdeps"
)

var hgo struct {
	lists  func() ([]InternalTest, []InternalBenchmark, []InternalFuzzTarget, []InternalExample)
	loop   func(run func() int) int
	stderr *os.File
}

// HgoStart is MainStart for a program of hgo test.
func HgoStart(importPath, modulePath string, lists func() ([]InternalTest, []InternalBenchmark, []InternalFuzzTarget, []InternalExample), loop func(run func() int) int) *M {
	testdeps.ImportPath = importPath
	//hgo:module testdeps.ModulePath = modulePath
	hgo.lists, hgo.loop = lists, loop
	hgo.stderr = os.Stderr // a second run with -json would leave nothing that keeps it open
	return MainStart(testdeps.TestDeps{}, nil, nil, nil, nil)
}

// Run runs the tests each time hgo asks for it.
func (m *M) Run() int {
	return hgo.loop(func() int {
		m.tests, m.benchmarks, m.fuzzTargets, m.examples = hgo.lists()
		// What a run leaves behind that the next would add to.
		cpuList, m.numRun, m.afterOnce = nil, 0, sync.Once{}
		numFailed.Store(0)
		return m.hgoRun()
	})
}

// HgoCode is the exit code after TestMain.
func HgoCode(m *M) int { return m.exitCode }
`

// replaceRun puts Run in package testing in the hands of hgo.
func (p *testPackage) replaceRun() error {
	dir := filepath.Join(p.ctx.GOROOT, "src", "testing")
	src, err := os.ReadFile(filepath.Join(dir, "testing.go"))
	if err != nil {
		return err
	}
	deps, err := os.ReadFile(filepath.Join(dir, "internal", "testdeps", "deps.go"))
	if err != nil {
		return err
	}
	if bytes.Count(src, []byte(testingRun)) != 1 {
		return errors.New("hgo test does not know package testing of this version of Go")
	}
	src = bytes.Replace(src, []byte(testingRun), []byte(strings.Replace(testingRun, "Run", "hgoRun", 1)), 1)
	add := testingFile
	if bytes.Contains(deps, []byte("\nvar ModulePath string\n")) {
		add = strings.Replace(add, "//hgo:module ", "", 1)
	}
	p.std = map[string]string{}
	for name, data := range map[string][]byte{"testing.go": src, "zz_hgo.go": []byte(add)} {
		p.std[filepath.Join(dir, name)] = filepath.Join(p.work, "std_"+name)
		if err := writeChanged(p.std[filepath.Join(dir, name)], data); err != nil {
			return err
		}
	}
	return nil
}

// writeChanged writes the file unless it has that content already: a new time
// would be a save.
func writeChanged(file string, data []byte) error {
	if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return os.WriteFile(file, data, 0o600)
}

// testList is what the generated main package has to know.
type testList struct {
	imports                    []string // `_test "example.com/app"`
	tests, benchmarks, fuzzing []string // `{"TestA", _test.TestA},`
	examples                   []string
	main                       string   // `_test.TestMain`
	debug                      []string // //go:debug lines
}

// generate writes the files of the overlay anew from what the package has now,
// and reports whether other files are in it than before.
func (p *testPackage) generate() (changed bool, err error) {
	replace := maps.Clone(p.std)
	var l, x testList // go test has the external tests last
	ents, err := os.ReadDir(p.dir)
	if err != nil {
		return false, err
	}
	own, inPackage, external, embeds := false, false, false, false
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || name[0] == '_' || name[0] == '.' {
			continue
		}
		test := strings.HasSuffix(name, "_test.go")
		if ok, err := p.ctx.MatchFile(p.dir, name); err == nil && !ok {
			continue
		}
		if !test && p.name != "main" {
			own = true
			continue
		}
		file := filepath.Join(p.dir, name)
		fi, err := os.Stat(file)
		if err != nil {
			continue // gone by now
		}
		data, err := build.ReadFile(file)
		if err != nil {
			return false, err
		}
		data = bytes.TrimPrefix(data, []byte("\ufeff"))
		fset := token.NewFileSet()
		// Mistakes are for the compiler to find. What was read before one is
		// in f.
		f, _ := parser.ParseFile(fset, file, data, parser.ParseComments)
		if f == nil || f.Name == nil {
			f = &ast.File{Name: ast.NewIdent(p.name)}
		}
		if !test && bytes.Equal(renameMain(f, fset, data), data) {
			continue
		}
		pkg, dir, list := "_test", p.dir, &l
		switch {
		case !test:
		case strings.HasSuffix(f.Name.Name, "_test") && f.Name.Name != p.name:
			pkg, dir, list, external = "_xtest", p.extDir, &x, true
			embeds = embeds || bytes.Contains(data, []byte("//go:embed "))
		default:
			inPackage = true
		}
		to := file
		if test {
			list.add(f, pkg)
			to = filepath.Join(dir, overlaid+strings.TrimSuffix(name, "_test.go")+".go")
			for line := range strings.Lines(string(data)) {
				if strings.HasPrefix(line, "package ") {
					break
				}
				if strings.HasPrefix(line, "//go:debug ") {
					l.debug = append(l.debug, strings.TrimSpace(line))
				}
			}
		}
		if p.name == "main" && dir == p.dir {
			data = renameMain(f, fset, data)
		}
		copied := filepath.Join(p.work, strings.TrimPrefix(pkg, "_")+"_"+name)
		data = append([]byte(build.LineDirective(file)), data...)
		if err := writeChanged(copied, data); err != nil {
			return false, err
		}
		// So that a save is one also if it left the file as it was.
		if err := os.Chtimes(copied, time.Time{}, fi.ModTime()); err != nil {
			return false, err
		}
		replace[to] = copied
	}
	l.join(&x)
	switch {
	case p.name == "main":
		for _, s := range []*[]string{&l.tests, &l.benchmarks, &l.fuzzing, &l.examples} {
			for i, line := range *s {
				(*s)[i] = strings.Replace(line, ", _test.", ", ", 1)
			}
		}
		l.main = strings.TrimPrefix(l.main, "_test.")
	default:
		l.imports = append(l.imports, l.imported("_test", p.path))
	}
	l.imports = append(l.imports, l.imported("_xtest", p.path+"/"+filepath.Base(p.extDir)))
	if !inPackage && !external && p.replace == nil {
		return false, errNoTests // later the user may be about to write some
	}
	// Both packages are always there: a program can't be patched to be without
	// one that it has.
	for pkg, dir := range map[string]string{p.name: p.dir, p.name + "_test": p.extDir} {
		if dir == p.dir && (own || p.name == "main") {
			continue
		}
		file := filepath.Join(p.work, "package_"+pkg+".go")
		if err := writeChanged(file, []byte("package "+pkg+"\n")); err != nil {
			return false, err
		}
		replace[filepath.Join(dir, overlaid+".go")] = file
	}
	p.embedded = nil
	if embeds {
		if err := p.findEmbeds(); err != nil {
			return false, err
		}
		maps.Copy(replace, p.embedded)
	}
	main := filepath.Join(p.work, "main.go")
	if err := writeChanged(main, []byte(l.program(p))); err != nil {
		return false, err
	}
	replace[filepath.Join(p.mainDir, overlaid+".main.go")] = main
	if maps.Equal(replace, p.replace) {
		return false, nil
	}
	p.replace = replace
	return true, writeOverlay(p.file, replace)
}

var errNoTests = errors.New("no test files")

// add adds the tests in a file of package pkg, by the rules of go test. One
// with a wrong signature is an error there; here the compiler reports it.
func (l *testList) add(f *ast.File, pkg string) {
	for _, d := range f.Decls {
		n, ok := d.(*ast.FuncDecl)
		if !ok || n.Recv != nil {
			continue
		}
		name := n.Name.Name
		entry := fmt.Sprintf("{%q, %s.%s},", name, pkg, name)
		switch {
		case name == "TestMain" && !takes(n, "T"):
			l.main = pkg + "." + name
		case isTest(name, "Test"):
			l.tests = append(l.tests, entry)
		case isTest(name, "Benchmark"):
			l.benchmarks = append(l.benchmarks, entry)
		case isTest(name, "Fuzz"):
			l.fuzzing = append(l.fuzzing, entry)
		}
	}
	ex := doc.Examples(f)
	slices.SortFunc(ex, func(a, b *doc.Example) int { return cmp.Compare(a.Order, b.Order) })
	for _, e := range ex {
		if e.Output != "" || e.EmptyOutput {
			l.examples = append(l.examples, fmt.Sprintf("{%q, %s.Example%s, %q, %t},", "Example"+e.Name, pkg, e.Name, e.Output, e.Unordered))
		}
	}
}

// join adds the tests of the external test package.
func (l *testList) join(x *testList) {
	l.tests, l.benchmarks = append(l.tests, x.tests...), append(l.benchmarks, x.benchmarks...)
	l.fuzzing, l.examples = append(l.fuzzing, x.fuzzing...), append(l.examples, x.examples...)
	l.debug = append(l.debug, x.debug...)
	switch {
	case l.main == "":
		l.main = x.main
	case x.main != "":
		l.main = "multiple_definitions_of_TestMain" // for the compiler to complain about
	}
}

// imported returns the import of a package under name, or under _ if nothing in
// it is used.
func (l *testList) imported(name, path string) string {
	uses := func(line string) bool { return strings.Contains(line, ", "+name+".") }
	if !strings.HasPrefix(l.main, name+".") && !slices.ContainsFunc(slices.Concat(l.tests, l.benchmarks, l.fuzzing, l.examples), uses) {
		name = "_"
	}
	return name + " " + strconv.Quote(path)
}

// takes reports whether the function has one parameter of type *T or
// *testing.T, with arg for T.
func takes(fn *ast.FuncDecl, arg string) bool {
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	if name, ok := ptr.X.(*ast.Ident); ok && name.Name == arg {
		return true
	}
	sel, ok := ptr.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == arg
}

// isTest reports whether name is that of a test: prefix, and then nothing or
// something that does not begin with a small letter.
func isTest(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	r, _ := utf8.DecodeRuneInString(rest)
	return ok && (rest == "" || !unicode.IsLower(r))
}

// program returns the source of the main package. The tests are in a function
// and not in variables, so that a patch can bring a new one.
func (l *testList) program(p *testPackage) string {
	var sb strings.Builder
	for _, d := range slices.Compact(slices.Sorted(slices.Values(l.debug))) {
		sb.WriteString(d + "\n")
	}
	sb.WriteString("\n// Code generated by hgo test. DO NOT EDIT.\n\npackage main\n\nimport (\n\t\"os\"\n\t\"testing\"\n\n\thgoagent \"" + agentPkg + "\"\n")
	for _, i := range l.imports {
		sb.WriteString("\t" + i + "\n")
	}
	sb.WriteString(")\n\nfunc hgoLists() ([]testing.InternalTest, []testing.InternalBenchmark, []testing.InternalFuzzTarget, []testing.InternalExample) {\n")
	for _, s := range []struct {
		name  string
		lines []string
	}{{"InternalTest", l.tests}, {"InternalBenchmark", l.benchmarks}, {"InternalFuzzTarget", l.fuzzing}, {"InternalExample", l.examples}} {
		name := strings.ToLower(s.name[8:9]) + s.name[9:]
		sb.WriteString("\t" + name + " := []testing." + s.name + "{\n\t\t" + strings.Join(s.lines, "\n\t\t") + "\n\t}\n")
	}
	sb.WriteString("\treturn test, benchmark, fuzzTarget, example\n}\n\nfunc main() {\n")
	fmt.Fprintf(&sb, "\tm := testing.HgoStart(%q, %q, hgoLists, hgoagent.RunTests)\n", p.path, p.module)
	if l.main != "" {
		sb.WriteString("\t" + l.main + "(m)\n\tos.Exit(testing.HgoCode(m))\n}\n")
	} else {
		sb.WriteString("\tos.Exit(m.Run())\n}\n")
	}
	return sb.String()
}

// renameMain gives the function main of a package under test, and what calls
// it, another name: the program has one of its own.
func renameMain(f *ast.File, fset *token.FileSet, src []byte) []byte {
	var obj *ast.Object
	var at []int
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
			obj = fn.Name.Obj
			at = append(at, fset.PositionFor(fn.Name.Pos(), false).Offset)
		}
	}
	keys := map[*ast.Ident]bool{} // of struct literals
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.KeyValueExpr:
			if k, ok := n.Key.(*ast.Ident); ok {
				keys[k] = true
			}
		case *ast.Ident:
			if n.Name == "main" && !keys[n] && (obj != nil && n.Obj == obj || slices.Contains(f.Unresolved, n)) {
				at = append(at, fset.PositionFor(n.Pos(), false).Offset)
			}
		}
		return true
	})
	slices.Sort(at)
	out := src
	for _, i := range slices.Backward(slices.Compact(at)) {
		out = slices.Concat(out[:i], []byte("hgoMain"), out[i+len("main"):])
	}
	return out
}

// findEmbeds finds the files that the external test package embeds. In its
// folder, which only the overlay has, the patterns match nothing.
func (p *testPackage) findEmbeds() error {
	began := time.Now().Add(-10 * time.Millisecond) // the times of folders are behind
	// Without -test the go command leaves the list empty.
	out, err := goOutput(p.goBin, p.dir, nil, append(append([]string{"list", "-e", "-test"}, p.flags...), "-f",
		fmt.Sprintf(`{{if eq .ImportPath %q}}{{join .XTestEmbedFiles "\n"}}{{end}}`, p.path), ".")...)
	if err != nil {
		return err
	}
	p.embedded = map[string]string{}
	defer func() {
		var last time.Time
		p.folders, last = p.embedFolders()
		if !last.Before(began) && !last.After(time.Now()) {
			p.folders = "" // a file that came meanwhile may be missing: list again
		}
	}()
	for name := range strings.Lines(out) {
		if name = filepath.FromSlash(strings.TrimSpace(name)); name != "" {
			p.embedded[filepath.Join(p.extDir, name)] = filepath.Join(p.dir, name)
		}
	}
	return nil
}

// embedFolders returns the state of the folders that have what the external
// tests embed: the overlay shows the files one by one, so nothing else would
// see that there is another. last is when the last one of them changed.
func (p *testPackage) embedFolders() (state string, last time.Time) {
	if p.embedded == nil {
		return "", last
	}
	dirs := map[string]bool{p.dir: true}
	for _, file := range p.embedded {
		for d := filepath.Dir(file); !dirs[d] && len(d) > len(p.dir); d = filepath.Dir(d) {
			dirs[d] = true
		}
	}
	var sb strings.Builder
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if fi, err := os.Stat(d); err == nil {
			fmt.Fprintf(&sb, "%s:%d;", d, fi.ModTime().UnixNano())
			if fi.ModTime().After(last) {
				last = fi.ModTime()
			}
		}
	}
	return sb.String(), last
}

// testFiles tells whether the test files of a folder changed, like watcher for
// what is in the overlay.
type testFiles struct {
	mtime, listed time.Time
	names         []string
	state         string
}

// changed looks at the files in dir. all counts also those that are no tests.
func (t *testFiles) changed(dir string, all bool) bool {
	fi, err := os.Stat(dir)
	if err != nil {
		return false // being replaced
	}
	if !upToDate(fi, t.mtime, t.listed) {
		now := time.Now()
		ents, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		t.names = t.names[:0]
		for _, e := range ents {
			if n := e.Name(); !e.IsDir() && strings.HasSuffix(n, ".go") && n[0] != '_' && n[0] != '.' && (all || strings.HasSuffix(n, "_test.go")) {
				t.names = append(t.names, n)
			}
		}
		t.mtime, t.listed = fi.ModTime(), now
	}
	var sb strings.Builder
	for _, n := range t.names {
		if fi, err := os.Stat(filepath.Join(dir, n)); err == nil {
			fmt.Fprintf(&sb, "%s:%d:%d;", n, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	old := t.state
	t.state = sb.String()
	return t.state != old
}

// refresh generates the overlay anew if a test file changed, and shows it to
// the watcher and to the go commands of a running program's build.
func (p *testPackage) refresh(r *runner) error {
	folders, _ := p.embedFolders()
	if !p.look.changed(p.dir, p.name == "main") && folders == p.folders {
		return nil
	}
	before := p.replace
	changed, err := p.generate()
	if err != nil {
		p.look.state = "" // try again
		return err
	}
	if !changed {
		return nil
	}
	build.SetOverlay(build.NewOverlay(p.replace))
	// Folders that only the overlay has never look changed.
	for _, d := range []string{p.dir, p.extDir, p.mainDir} {
		delete(r.watch.dirs, d)
	}
	if r.dev == nil {
		return nil
	}
	for from := range before {
		delete(r.dev.replace, from)
	}
	maps.Copy(r.dev.replace, p.replace)
	return writeOverlay(r.dev.overlayFile, r.dev.replace)
}

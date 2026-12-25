package build

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// Flags are the go build flags that hgo has to carry out itself, since it
// runs the compiler for a patch and not go build. The others are in
// Builder.ListFlags.
type Flags struct {
	Trimpath bool      // -trimpath
	P        int       // -p; 0 without it
	X        io.Writer // -x: where to print the commands; nil without it
	LinkVars []string  // the variables that -ldflags -X sets, by symbol
}

// Jobs returns how many programs to run at the same time: that of -p.
func (f Flags) Jobs() int { return cmp.Or(f.P, runtime.GOMAXPROCS(0)) }

// trace prints a command as go build -x does, as a shell would run it.
func (f Flags) trace(dir string, env []string, name string, args []string) {
	if f.X == nil {
		return
	}
	var line []string
	for _, a := range slices.Concat(env, []string{name}, args) {
		line = append(line, shellQuote(a))
	}
	fmt.Fprintf(f.X, "cd %s\n%s\n", shellQuote(dir), strings.Join(line, " "))
}

var plainWord = regexp.MustCompile(`^[\w@%+=:,./\\~-]+$`)

func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sourceNames are the names that the compiled code has for its source files,
// in stack traces and for runtime.Caller. The compiler gets copies of them. With
// -trimpath the names are not paths, and the contents of files of the user's
// overlay are elsewhere.
type sourceNames struct {
	names   map[string]string // by the path of the file with the contents
	paths   map[string]string // where the user sees that file, by name
	overlay map[string]string // the file with the contents, by path of the copy, if it is elsewhere
	copies  string            // the folder with the copies
	dir     string            // and that of the package
	base    string            // the same in the names
	rewrite string            // the compiler's -trimpath flag
}

// sourceNames returns the names of the package's Go files, which are what go
// build gives them. The compiler gets the copies in the folder copies.
func (b *Builder) sourceNames(info *pkgInfo, copies string) sourceNames {
	n := sourceNames{names: map[string]string{}, paths: map[string]string{}, overlay: map[string]string{}, copies: copies, dir: info.dir}
	dir := info.dir // in the names
	if b.Flags.Trimpath {
		dir = info.importPath
		n.rewrite = info.dir + "=>" + dir + ";" // for //line comments
	}
	n.base, n.rewrite = dir, copies+"=>"+dir+";"+n.rewrite
	for _, f := range info.goFiles {
		path, name := filepath.Join(info.dir, f), filepath.ToSlash(filepath.Join(dir, f))
		actual := FS.Actual(path)
		n.names[actual], n.paths[name] = name, path
		if actual != path {
			n.overlay[filepath.Join(copies, f)] = actual
		}
	}
	return n
}

// flags are the compiler's flags for the names.
func (n sourceNames) flags() []string {
	return []string{"-trimpath", n.rewrite}
}

// named returns the contents of files by the names instead of the paths. A
// file that begins with a line made by LineDirective has the name in it.
func (n sourceNames) named(sources map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(sources))
	for path, data := range sources {
		name := n.names[path]
		if rest, ok := bytes.CutPrefix(data, []byte("//line ")); ok {
			if line, rest, ok := bytes.Cut(rest, []byte("\n")); ok && bytes.HasSuffix(line, []byte(":1:1")) {
				name, data = strings.TrimSuffix(string(line), ":1:1"), rest
				if in, ok := strings.CutPrefix(name, filepath.ToSlash(n.dir)+"/"); ok {
					name = filepath.ToSlash(n.base) + "/" + in
				}
			}
		}
		out[name] = data
	}
	return out
}

// LineDirective is the first line of a copy of file that stands for it in the
// overlay: with it, the code and the compiler's messages name the original.
func LineDirective(file string) string { return "//line " + filepath.ToSlash(file) + ":1:1\n" }

// located puts the paths of the files in the place of their names, and of the
// copies, in the compiler's messages.
func (n sourceNames) located(msg string) string {
	for c, actual := range n.overlay {
		msg = strings.ReplaceAll(msg, c+":", actual+":")
	}
	msg = strings.ReplaceAll(msg, n.copies+string(filepath.Separator), n.dir+string(filepath.Separator))
	return sourcePos.ReplaceAllStringFunc(msg, func(s string) string {
		m := sourcePos.FindStringSubmatch(s)
		if path, ok := n.paths[m[2]]; ok {
			return m[1] + path + m[3]
		}
		if in, ok := strings.CutPrefix(m[2], filepath.ToSlash(n.base)+"/"); ok { // LineDirective
			return m[1] + filepath.Join(n.dir, in) + m[3]
		}
		return s
	})
}

// sourcePos is a position in a source file.
var sourcePos = regexp.MustCompile(`(?m)(^|\s)([^\s:]+\.go)(:\d+)`)

// goEnv returns settings of the go command.
func (b *Builder) goEnv(dir string, names ...string) (map[string]string, error) {
	out, err := b.run(dir, append([]string{"env", "-json"}, names...)...)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return nil, fmt.Errorf("build: unexpected go env output %q", out)
	}
	return env, nil
}

// asmDefines are the macros go build defines for assembly files, for the
// settings that go env reports.
func asmDefines(env map[string]string) []string {
	defs := []string{"GOOS_" + env["GOOS"], "GOARCH_" + env["GOARCH"]}
	switch env["GOARCH"] {
	case "amd64":
		defs = append(defs, "GOAMD64_"+env["GOAMD64"])
	case "arm64":
		// v8.0 is the only version without these instructions, but can name
		// them: v8.0,lse.
		if v := env["GOARM64"]; strings.Contains(v, ",lse") || v != "" && !strings.HasPrefix(v, "v8.0") {
			defs = append(defs, "GOARM64_LSE")
		}
	}
	var flags []string
	for _, d := range defs {
		flags = append(flags, "-D", d)
	}
	return flags
}

// run runs the go command in dir and returns its standard output.
func (b *Builder) run(dir string, args ...string) (string, error) {
	b.Flags.trace(dir, b.Env, b.Go, args)
	return runEnv(dir, b.Env, b.Go, args...)
}

// existing returns dir, or the nearest folder above it if only the overlay has
// it: a command cannot run there.
func existing(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}

// PlaceOf returns the folder to run the go command in for the package in dir,
// and the argument that names the package there.
func PlaceOf(dir string) (cwd, arg string) {
	cwd = existing(dir)
	rel, err := filepath.Rel(cwd, dir)
	if err != nil || rel == "." {
		return dir, "."
	}
	return cwd, "./" + filepath.ToSlash(rel)
}

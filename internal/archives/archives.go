// Package archives finds the compiled packages (archives) that a program is
// linked from.
//
// Until Go 1.27, go list -export names them. From Go 1.28 on it names files
// with type information only, in a format the compiler does not read, so this
// package asks the go command what it would pass to the linker.
package archives

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// linkDir is the folder, in an overlay, of the main package made up for the
// question. It lies in the folder of the package that is asked about, so
// that it may import the internal packages that one may.
const linkDir = "zz_hgo_link"

// Go is a go command, with what it was told to build the program.
type Go struct {
	Cmd   string
	Flags []string // -gcflags, -tags, -overlay, ...
	Env   []string // added to the environment
}

// Error is a go command that failed.
type Error struct {
	Cmd    string // "go build"
	Err    error
	Stderr string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %v\n%s", e.Cmd, e.Err, strings.TrimSpace(e.Stderr))
}

func (e *Error) Unwrap() error { return e.Err }

// Linked returns the archives that a program is linked from if it is in dir
// and imports the packages imports: those and all they need, by import path.
// Archives that are not in the build cache are built. dir must be absolute
// and in a module, and imports must not have "C".
func (g Go) Linked(dir string, imports []string) (map[string]string, error) {
	flags, clean, err := g.mainPackage(dir, imports)
	if err != nil {
		return nil, err
	}
	defer clean()
	for built := false; ; built = true {
		// -n prints the commands of a build, among them the one that writes
		// the linker's list of archives, and runs none. It looks up what is in
		// the build cache as a build does. The file -o names does not exist:
		// if it did, the link could be up to date. -buildvcs matters to the
		// main package only, and takes time.
		msgs, err := g.run(dir, "build", append(flags, "-n", "-buildvcs=false", "-o", filepath.Join(dir, linkDir, "none"), "./"+linkDir)...)
		if err != nil {
			return nil, err
		}
		linked := importcfg(msgs)
		if linked["runtime"] == "" {
			return nil, errors.New("go build -n did not print the archives the program is linked from; this Go version is not supported")
		}
		var missing []string
		for pkg, file := range linked {
			if strings.HasPrefix(file, "$WORK") {
				missing = append(missing, pkg)
			}
		}
		if len(missing) == 0 {
			return linked, nil
		}
		if built {
			slices.Sort(missing)
			// Go 1.28 stops filling the cache when the disk is nearly full.
			return nil, fmt.Errorf("the go command built %s but did not keep it in its cache; is the disk full?", strings.Join(missing, ", "))
		}
		if _, err := g.run(dir, "build", slices.Concat(g.Flags, []string{"runtime"}, imports)...); err != nil {
			return nil, err
		}
	}
}

// mainPackage makes up a main package in dir/linkDir that imports imports. It
// returns the flags to build it with, and a function to call after that.
func (g Go) mainPackage(dir string, imports []string) (flags []string, clean func(), err error) {
	var overlay struct{ Replace map[string]string }
	for _, f := range g.Flags {
		if file, ok := strings.CutPrefix(f, "-overlay="); ok { // the last one counts
			data, err := os.ReadFile(file)
			if err == nil {
				overlay.Replace = nil
				err = json.Unmarshal(data, &overlay)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("overlay: %w", err)
			}
		}
	}
	tmp, err := os.MkdirTemp("", "hotgraft-link-")
	if err != nil {
		return nil, nil, err
	}
	clean = func() { _ = os.RemoveAll(tmp) }
	var src strings.Builder
	src.WriteString("package main\n\n")
	for _, p := range imports {
		fmt.Fprintf(&src, "import _ %q\n", p)
	}
	src.WriteString("\nfunc main() {}\n")
	mainFile, overlayFile := filepath.Join(tmp, "main.go"), filepath.Join(tmp, "overlay.json")
	if overlay.Replace == nil {
		overlay.Replace = map[string]string{}
	}
	overlay.Replace[filepath.Join(dir, linkDir, "main.go")] = mainFile
	data, err := json.Marshal(overlay)
	if err = errors.Join(err, os.WriteFile(mainFile, []byte(src.String()), 0o600), os.WriteFile(overlayFile, data, 0o600)); err != nil {
		clean()
		return nil, nil, err
	}
	return append(slices.Clip(g.Flags), "-overlay="+overlayFile), clean, nil
}

// importcfg returns the archives in the linker's importcfg file that the
// output of go build -n shows, by import path, without the main package:
//
//	cat >$WORK/b001/importcfg.link << 'EOF' # internal
//	packagefile fmt=/home/me/.cache/go-build/64/64...-d
//	...
//	EOF
//
// A package that would be compiled first has a path in $WORK.
func importcfg(msgs string) map[string]string {
	files := map[string]string{}
	in := false
	for line := range strings.Lines(msgs) {
		line = strings.TrimRight(line, "\r\n")
		if !in {
			in = strings.HasPrefix(line, "cat >") && strings.Contains(line, "importcfg.link")
			continue
		}
		if line == "EOF" {
			break
		}
		if l, ok := strings.CutPrefix(line, "packagefile "); ok {
			if pkg, file, ok := strings.Cut(l, "="); ok && pkg != linkDir && !strings.HasSuffix(pkg, "/"+linkDir) {
				files[pkg] = file
			}
		}
	}
	return files
}

// run runs a go command in dir and returns what it printed to stderr.
func (g Go) run(dir, cmd string, args ...string) (string, error) {
	c := exec.Command(g.Cmd, append([]string{cmd}, args...)...)
	c.Dir = dir
	c.Env = append(os.Environ(), g.Env...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		return "", &Error{"go " + cmd, err, stderr.String()}
	}
	return stderr.String(), nil
}

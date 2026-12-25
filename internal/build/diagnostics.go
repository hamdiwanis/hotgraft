package build

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Diagnostic is one mistake in the program's source.
type Diagnostic struct {
	File    string // absolute path
	Line    int
	Column  int // in bytes, from 1; 0 if unknown
	Message string
}

// Diagnostics returns the mistakes that err, an error of this package, is
// about. It is empty for an error that names no place in a file.
func Diagnostics(err error) []Diagnostic {
	var ce *CompileError
	if errors.As(err, &ce) {
		return ce.Diagnostics
	}
	var cmd *CmdError
	if errors.As(err, &cmd) {
		return ParseDiagnostics(cmd.Stderr, cmd.Dir)
	}
	return nil
}

// position is how the go command and the compiler begin a message.
var position = regexp.MustCompile(`^(\S.*?\.(?:go|s|mod|work)):(\d+)(?::(\d+))?: (.+)$`)

// ParseDiagnostics finds the messages about a place in a file in the output
// of a go command that ran in dir. Indented lines continue a message.
func ParseDiagnostics(output, dir string) []Diagnostic {
	var out []Diagnostic
	more := false // the last line began or continued a message
	for l := range strings.Lines(output) {
		l = strings.TrimRight(l, "\r\n")
		if m := position.FindStringSubmatch(l); m != nil {
			d := Diagnostic{File: filepath.FromSlash(m[1]), Message: m[4]}
			if !filepath.IsAbs(d.File) {
				d.File = filepath.Join(dir, d.File)
			}
			d.Line, _ = strconv.Atoi(m[2])
			d.Column, _ = strconv.Atoi(m[3])
			out, more = append(out, d), true
			continue
		}
		more = more && strings.HasPrefix(l, "\t")
		if more {
			out[len(out)-1].Message += "\n" + l
		}
	}
	// go list repeats what is wrong with a package's imports.
	var uniq []Diagnostic
	for _, d := range out {
		if !slices.Contains(uniq, d) {
			uniq = append(uniq, d)
		}
	}
	return uniq
}

// Command gen maintains internal/goloader/toolchain: the few pieces of the Go
// toolchain that hotgraft needs to read object files the compiler writes.
//
//	go run ./internal/goloader/toolchain/gen -goroot $(go1.N env GOROOT)
//	    writes the per-version tables for go1.N (built-in function list,
//	    FuncID constants, relocation types, symbol kinds) and updates the
//	    supported-version guard and the lists of all versions.
//	... -shared   also re-copies the shared files from that GOROOT.
//	... -check    reports shared files and tables that differ from that
//	              GOROOT's (exit 1).
//
// Shared files are the object-format reader and helpers. They change rarely
// (the format magic has been "go120ld" since Go 1.20); -check is how a new Go
// release is vetted. Per-version files are what changes between releases, and
// between a release candidate and its release.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// sharedFrom names the release the shared files were copied from. They hold
// what every supported version needs, so they come from the newest and differ
// from the older ones'.
const sharedFrom = "SHARED_FROM"

const mod = "github.com/hamdiwanis/hotgraft/internal/goloader/toolchain"

// shared lists GOROOT/src files copied as they are, apart from rewrite.
var shared = map[string]string{
	"cmd/internal/goobj/objfile.go":   "goobj/objfile.go",
	"cmd/internal/goobj/funcinfo.go":  "goobj/funcinfo.go",
	"cmd/internal/goobj/builtin.go":   "goobj/builtin.go",
	"cmd/internal/archive/archive.go": "archive/archive.go",
	"cmd/internal/gcprog/gcprog.go":   "gcprog/gcprog.go",
	"cmd/internal/bio/buf.go":         "bio/buf.go",
	"cmd/internal/bio/buf_mmap.go":    "bio/buf_mmap.go",
	"cmd/internal/bio/buf_nommap.go":  "bio/buf_nommap.go",
	"cmd/internal/sys/arch.go":        "sys/arch.go",
	"cmd/internal/sys/args.go":        "sys/args.go",
	"cmd/internal/objabi/head.go":     "objabi/head.go",
	"cmd/internal/objabi/funcid.go":   "objabi/funcid.go",
	"cmd/internal/objabi/path.go":     "objabi/path.go",
}

var imports = map[string]string{
	"cmd/internal/bio":   mod + "/bio",
	"cmd/internal/goobj": mod + "/goobj",
	"internal/abi":       mod + "/abi",
}

// rewrite makes a GOROOT file build outside the toolchain. Every change is
// listed here so a reviewer can see the copies are otherwise verbatim.
func rewrite(dst string, b []byte) []byte {
	s := string(b)
	for from, to := range imports {
		s = strings.ReplaceAll(s, `"`+from+`"`, `"`+to+`"`)
	}
	switch dst {
	case "goobj/builtin.go":
		// RegabiWrappers is on for every supported port (amd64, arm64).
		s = strings.Replace(s, "import \"internal/buildcfg\"\n", "", 1)
		s = strings.Replace(s, "buildcfg.Experiment.RegabiWrappers && ", "", 1)
	case "sys/arch.go":
		// Only distinct values are needed, not internal/goarch's.
		s = strings.Replace(s, "\t\"internal/goarch\"\n", "", 1)
		s = strings.Replace(s, "type ArchFamily = goarch.ArchFamilyType", "type ArchFamily uint8", 1)
		first := true
		s = regexp.MustCompile(`(?m)^\t(\w+)(\s*)= goarch\.\w+$`).ReplaceAllStringFunc(s, func(m string) string {
			name := strings.Fields(m)[0]
			if first {
				first = false
				return "\t" + name + " ArchFamily = iota"
			}
			return "\t" + name
		})
	}
	return []byte(s)
}

func main() {
	goroot := flag.String("goroot", "", "GOROOT of the Go release to read")
	doShared := flag.Bool("shared", false, "re-copy the shared files too")
	check := flag.Bool("check", false, "only report files that differ")
	flag.Parse()
	if *goroot == "" {
		fail("need -goroot")
	}
	out := "internal/goloader/toolchain"
	if _, err := os.Stat(filepath.Join(out, "gen")); err != nil {
		fail("run from the repository root")
	}
	ver, minor := goVersion(*goroot)

	perVersion := tables(*goroot, ver, minor)
	if *check {
		var drift []string
		from := strings.TrimSpace(string(read(filepath.Join(out, sharedFrom))))
		older := minor < minorOf(from)
		for src, dst := range shared {
			if older {
				break
			}
			want := rewrite(dst, read(filepath.Join(*goroot, "src", src)))
			if !bytes.Equal(want, checkedOut(filepath.Join(out, dst))) {
				drift = append(drift, dst)
			}
		}
		for dst, want := range perVersion {
			if !bytes.Equal(withoutHead(want), withoutHead(checkedOut(filepath.Join(out, dst)))) {
				drift = append(drift, dst)
			}
		}
		for dst, want := range allVersions(out) {
			if !bytes.Equal(want, checkedOut(filepath.Join(out, dst))) {
				drift = append(drift, dst)
			}
		}
		sort.Strings(drift)
		if len(drift) > 0 {
			fmt.Printf("%s: files differ: %s\n", ver, strings.Join(drift, ", "))
			os.Exit(1)
		}
		if older {
			fmt.Printf("%s: tables match (the shared files are from %s)\n", ver, from)
		} else {
			fmt.Printf("%s: shared files and tables match\n", ver)
		}
		return
	}

	if *doShared {
		for src, dst := range shared {
			write(filepath.Join(out, dst), rewrite(dst, read(filepath.Join(*goroot, "src", src))))
		}
		license := read(filepath.Join(*goroot, "LICENSE"))
		write(filepath.Join(out, "LICENSE"), license)
		write(filepath.Join(out, sharedFrom), []byte(ver+"\n"))
	}
	for dst, b := range perVersion {
		write(filepath.Join(out, dst), b)
	}
	guard(out)
	for dst, b := range allVersions(out) {
		write(filepath.Join(out, dst), b)
	}
	fmt.Printf("wrote tables for %s\n", ver)
}

// checkedOut returns the content of a file of the repository, or nothing if it
// isn't there. On Windows, Git can give the lines CRLF ends.
func checkedOut(p string) []byte {
	b, _ := os.ReadFile(p)
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

const headPrefix = "// Code generated by toolchain/gen from "

// withoutHead returns a table without the line that names the release it was
// made from: patch releases have the same tables.
func withoutHead(b []byte) []byte {
	return regexp.MustCompile("(?m)^"+headPrefix+".*$").ReplaceAll(b, nil)
}

// tables returns the per-version files for the release in goroot, by path.
func tables(goroot, ver string, minor int) map[string][]byte {
	files := map[string][]byte{}
	tag := fmt.Sprintf("//go:build go1.%d && !go1.%d\n\n", minor, minor+1)
	head := fmt.Sprintf(headPrefix+"%s; DO NOT EDIT.\n\n", ver)

	// Built-in runtime functions, referred to by index in object files.
	bl := string(read(filepath.Join(goroot, "src/cmd/internal/goobj/builtinlist.go")))
	bl = bl[strings.Index(bl, "package goobj"):]
	files[fmt.Sprintf("goobj/builtinlist_go1_%d.go", minor)] = []byte(tag + head + bl)

	// FuncID and FuncFlag, written into each loaded function's metadata.
	st := string(read(filepath.Join(goroot, "src/internal/abi/symtab.go")))
	abi := "package abi\n\n" + block(st, "type FuncFlag uint8") + "\n" + block(st, "type FuncID uint8")
	files[fmt.Sprintf("abi/symtab_go1_%d.go", minor)] = []byte(tag + head + abi)

	// Relocation types and symbol kinds: numbered by iota, renumbered when
	// a release adds one.
	for _, f := range []string{"reloctype", "reloctype_string", "symkind", "symkind_string"} {
		src := string(read(filepath.Join(goroot, "src/cmd/internal/objabi", f+".go")))
		src = src[strings.Index(src, "package objabi"):]
		files[fmt.Sprintf("objabi/%s_go1_%d.go", f, minor)] = []byte(tag + head + src)
	}
	return files
}

// block returns the type declaration starting with decl and the const block
// that follows it.
func block(src, decl string) string {
	i := strings.Index(src, decl)
	if i < 0 {
		fail("not found: " + decl)
	}
	j := strings.Index(src[i:], "\n)\n")
	return src[i : i+j+3]
}

// allVersions returns files that every build has, by path: the names that go
// with the numbers in the objects of each release there are tables for. The
// tables are only for programs built with that release, and hgo also reads the
// objects of others.
func allVersions(out string) map[string][]byte {
	file := func(pkg, table, decl string, pattern *regexp.Regexp) []byte {
		var b bytes.Buffer
		fmt.Fprintf(&b, "// Code generated by toolchain/gen; DO NOT EDIT.\n\npackage %s\n\n%s {\n\tswitch release {\n", pkg, decl)
		files, _ := filepath.Glob(filepath.Join(out, pkg, table+"_go1_*.go"))
		sort.Strings(files)
		for _, f := range files {
			minor := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), table+"_go1_"), ".go")
			fmt.Fprintf(&b, "\tcase \"go1.%s\":\n\t\treturn []string{\n", minor)
			for _, m := range pattern.FindAllStringSubmatch(string(checkedOut(f)), -1) {
				fmt.Fprintf(&b, "\t\t\t%q,\n", m[1])
			}
			b.WriteString("\t\t}\n")
		}
		b.WriteString("\t}\n\treturn nil\n}\n")
		return b.Bytes()
	}
	return map[string][]byte{
		"goobj/builtins.go": file("goobj", "builtinlist",
			"// BuiltinsOf returns what the objects of a release, such as \"go1.25\", refer to\n"+
				"// by number, or nil if it is not known.\nfunc BuiltinsOf(release string) []string",
			regexp.MustCompile(`(?m)^\t\{"(.*)", \d\},$`)),
		"objabi/reloctypes.go": file("objabi", "reloctype",
			"// RelocTypesOf returns the relocation types of a release, such as \"go1.25\", or\n"+
				"// nil if they are not known. The first is number 1.\nfunc RelocTypesOf(release string) []string",
			regexp.MustCompile(`(?m)^\t(R_\w+)(?: RelocType = 1 \+ iota)?$`)),
	}
}

// guard writes a file that fails the build, with a readable message, on any
// Go version without generated tables.
func guard(out string) {
	files, _ := filepath.Glob(filepath.Join(out, "goobj/builtinlist_go1_*.go"))
	var vs []int
	for _, f := range files {
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "builtinlist_go1_"), ".go"))
		vs = append(vs, n)
	}
	sort.Ints(vs)
	lo, hi := vs[0], vs[len(vs)-1]
	for i, v := range vs {
		if v != lo+i {
			fail("supported versions must be contiguous")
		}
	}
	name := fmt.Sprintf("hotgraft_supports_go1_%d_to_go1_%d_only", lo, hi)
	src := fmt.Sprintf("//go:build !go1.%d || go1.%d\n\n// Code generated by toolchain/gen; DO NOT EDIT.\n\npackage goobj\n\n"+
		"// This Go version has no generated tables: run toolchain/gen for it.\nvar _ = %s\n", lo, hi+1, name)
	write(filepath.Join(out, "goobj/unsupported.go"), []byte(src))
}

func goVersion(goroot string) (string, int) {
	v := strings.SplitN(strings.TrimSpace(string(read(filepath.Join(goroot, "VERSION")))), "\n", 2)[0]
	return v, minorOf(v)
}

// minorOf returns 28 for go1.28.1 and go1.28rc1.
func minorOf(v string) int {
	m := regexp.MustCompile(`^go1\.(\d+)`).FindStringSubmatch(v)
	if m == nil {
		fail("unexpected version: " + v)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func read(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		fail(err.Error())
	}
	return b
}

func write(p string, b []byte) {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		fail(err.Error())
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "gen:", msg)
	os.Exit(1)
}

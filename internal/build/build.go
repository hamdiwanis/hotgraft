// Package build compiles one Go package into an object file that the agent
// can load.
package build

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/hamdiwanis/hotgraft/internal/archives"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// Result describes a compiled patch object.
type Result struct {
	Object     string        // path of the .o file
	PkgPath    string        // symbol prefix: "main" or the import path
	ImportPath string        // import path of the package
	Listed     time.Duration // time spent in go list (0 if what it said last still holds)
	Compile    time.Duration // time spent in go tool compile
	ImportCfg  string        // importcfg: the archive of every dependency
	Files      []string      // copies of the Go files, which it was compiled from
	Imports    []string      // import paths of the package's imports, sorted
	Blank      []string      // those only imported as _
	// Captures returns what the package's closures capture. It may have to
	// wait for the compiler, which uses files in outDir until then.
	Captures func() diff.Captures
	Leaks    func() diff.Leaks // the same for where the parameters go
	Asm      string            // a hash of the package's assembly files; "" without any
	C        string            // the same for its C code, if it uses cgo
	Sources  map[string][]byte // the contents of Files, by the names that the object has for them
	Archives map[string]string // those that go list reported, by import path
	// Variant compiles other sources of the package, with archives in place of
	// Archives, and ctx, overrides and cores as in Builder.Compile, and returns
	// the object. It works in outDir too. sources returns them, by name, for the
	// folder that they are put in.
	Variant func(ctx context.Context, sources func(dir string) (map[string][]byte, error), archives, overrides map[string]string, cores int) (string, error)

	info    *pkgInfo
	sources map[string][]byte // the contents of the package's Go files, by path
}

// pkgInfo is what go list tells us about a package. It stays valid while
// nothing go list looks at changes (see sourceStamp).
type pkgInfo struct {
	importPath string
	name       string
	dir        string
	goFiles    []string
	imports    []string
	blank      []string          // the imports that are only there as _
	archives   *archiveSet       // the compiled packages it is built with
	own        map[string]string // those of the program's own module, and itself: directory -> import path
	swig       bool              // has files for SWIG
	embedCfg   []byte            // for //go:embed, as go build writes it
	lang       string            // the module's language version (-lang), as go build passes it
	cgoFiles   []string          // the Go files that import "C" (cgo.go)
	cFiles     []string          // the files that the C compiler gets then, and headers
	sFiles     []string          // assembly files: their ABIs are passed to the compiler (-symabis)
	modFiles   []string          // go.mod, go.sum, go.work: a change means new dependencies
	modStamp   string            // a hash of their contents
	stamp      string            // sourceStamp
}

// archiveSet is the compiled packages, by import path, in an answer of go list.
type archiveSet struct{ files map[string]string }

// exist reports whether all archives are still there: go clean -cache removes
// them.
func (a *archiveSet) exist() bool {
	for _, f := range a.files {
		if _, err := os.Stat(f); err != nil {
			return false
		}
	}
	return true
}

// DepsChanged is returned when packages outside the program's own modules are
// not those the program was linked from any more: a patch would be compiled
// against types and constants the program does not have.
type DepsChanged struct{ Packages []string }

func (e *DepsChanged) Error() string {
	return "dependencies changed: " + strings.Join(e.Packages, ", ")
}

// DevGCFlags are the compiler flags hgo run builds a program with, for all
// packages. wrapglobalmapctl keeps the initial values of large maps in the
// package's init function. The compiler gives each a function of its own
// otherwise, which the linker drops if nothing uses the map: a patch that is
// the first to use it would find it empty. zerocopy=0 makes []byte(s) a copy
// even where nothing writes to it: a patch may make a function write to what it
// gets, while its callers still pass the string itself.
//
// Patches are compiled without wrapglobalmapctl. They take the map from the
// program, so it makes no difference to them, and before Go 1.27 the compiler
// uses one core only with it.
const DevGCFlags = "-l " + noZeroCopy + " " + keepMaps

const (
	noZeroCopy = "-d=zerocopy=0"
	keepMaps   = "-d=wrapglobalmapctl=1"
)

// Builder compiles packages with one toolchain, for one running program. What
// go list reports is kept in memory only: from one run to the next the Go
// version or a dependency may have changed without a trace in the package.
type Builder struct {
	Go string // go command; must be the toolchain the program was built with
	// GCFlags are the compiler flags the whole program was built with ("-l"
	// if empty): go list then reports the very archives it was linked from.
	GCFlags string
	// ListFlags are the build flags the program was built with besides the
	// compiler's (-overlay, -modfile, ...): go list needs them to report the
	// same packages and archives.
	ListFlags []string
	// Env is added to the environment of every go command (GOWORK for a
	// workspace).
	Env    []string
	Flags  Flags
	mu     sync.Mutex
	cache  map[string]*pkgInfo
	linked map[string]string // the archives the program was linked from (Load)
	// imports are the imports of the program's own packages, by import path,
	// as last listed. Unlike cache it has all of them.
	imports map[string][]string
	embeds  map[string]Embeds // the same for what they embed, by directory
	// archives are all that go list has reported, by import path.
	archives map[string]string
	asmD     []string // -D flags for the assembler, from go env
	// goVersion is what go env GOVERSION says.
	goVersion string
	root      string               // the folder of the program's main package (Load)
	listing   sync.Mutex           // held while go list runs
	seen      *seen                // since the last Refresh; nil without one
	cgoMade   map[string]*cgoFiles // the last ones, by directory of the package
}

// seen is what a Builder found out about things that all packages share. There
// can be a thousand archives, and as many packages of the program.
type seen struct {
	sync.Mutex
	exist map[*archiveSet]bool
	mod   map[string]string // stamps of go.mod and so on, by the files' names
}

// Refresh is for a caller that asks about many packages at once, as they are
// now: whether the archives still exist and go.mod changed is looked up only
// once until the next Refresh.
func (b *Builder) Refresh() {
	b.mu.Lock()
	b.seen = &seen{exist: map[*archiveSet]bool{}, mod: map[string]string{}}
	b.mu.Unlock()
}

// shared reports whether info still holds as far as that is the same for all
// packages.
func (b *Builder) shared(info *pkgInfo) bool {
	b.mu.Lock()
	s := b.seen
	b.mu.Unlock()
	if s == nil {
		return info.archives.exist() && Stamp(info.modFiles) == info.modStamp
	}
	s.Lock()
	defer s.Unlock()
	there, ok := s.exist[info.archives]
	if !ok {
		there = info.archives.exist()
		s.exist[info.archives] = there
	}
	files := strings.Join(info.modFiles, "\x00")
	stamp, ok := s.mod[files]
	if !ok {
		stamp = Stamp(info.modFiles)
		s.mod[files] = stamp
	}
	return there && stamp == info.modStamp
}

// patchFlags are the compiler flags for a patch: those of the program's dev
// build but for wrapglobalmapctl. -l: with inlining on, a changed function
// would be copied into its callers and they would look changed too. -N, if a
// debugger is to find the variables: functions compiled with and without it can
// call each other, but each would look changed.
func (b *Builder) patchFlags() []string {
	flags := slices.DeleteFunc(strings.Fields(cmp.Or(b.GCFlags, "-l")), func(f string) bool { return f == noZeroCopy || f == keepMaps })
	return append(flags, noZeroCopy)
}

// Load asks the go command about the program in dir, which was just built,
// and returns its own packages (those of the main module or the workspace,
// the code a developer edits) as a map from directory to import path.
func (b *Builder) Load(dir string) (map[string]string, error) {
	info, err := b.list(dir)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.linked, b.root = info.archives.files, info.dir
	b.mu.Unlock()
	return info.own, nil
}

// Own returns the program's own packages that the package in dir is built
// from now, itself included, like Load.
func (b *Builder) Own(dir string) (map[string]string, error) {
	info, _, err := b.info(dir)
	if err != nil {
		return nil, err
	}
	return info.own, nil
}

// Imports returns the import paths of the imports of the package in dir.
func (b *Builder) Imports(dir string) ([]string, error) {
	info, _, err := b.info(dir)
	if err != nil {
		return nil, err
	}
	return info.imports, nil
}

// Embeds is what a package embeds with //go:embed.
type Embeds struct {
	Patterns []string // as go list reports them, sorted
	Files    []string // the files they match: paths with slashes, relative to the package's directory
}

// Embeds returns what the package in dir embeds, as go list said last: ask
// something else about the package first to know what it embeds now.
func (b *Builder) Embeds(dir string) Embeds {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.embeds[dir]
}

// Deps returns the import paths of pkg, one of the packages found by Load,
// and of those of the program's own packages it imports, directly or not.
func (b *Builder) Deps(pkg string) map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]bool{}
	var visit func(p string)
	visit = func(p string) {
		if imps, ok := b.imports[p]; ok && !out[p] {
			out[p] = true
			for _, i := range imps {
				visit(i)
			}
		}
	}
	visit(pkg)
	return out
}

// Linked reports whether the program was linked with pkg, going by Load.
func (b *Builder) Linked(pkg string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.linked[pkg]
	return ok
}

// Archives returns the compiled packages the program consists of, by import
// path, and those that packages of its own import by now.
func (b *Builder) Archives() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.archives)
}

// Imported reports whether one of the program's own packages imports pkg now.
func (b *Builder) Imported(pkg string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, imports := range b.imports {
		if slices.Contains(imports, pkg) {
			return true
		}
	}
	return false
}

// HasInit reports whether the compiled package pkg in file, or one it
// imports, has anything to do at startup.
func HasInit(file, pkg string) (bool, error) {
	data, err := os.ReadFile(file)
	return bytes.Contains(data, []byte(goloader.PathToPrefix(pkg)+"..inittask")), err
}

// Compile compiles the package in dir into outDir, from copies of its files:
// they may be saved, and even restored, while the compilers run, and everything
// in the result has to be about one version. overrides maps import
// paths to compiled objects to use instead of the archives go list reported
// for them: the latest compilation of the program's own packages, whose
// export data (exported API, constants) may have changed since.
//
// cores is how many cores the compiler should use. It uses only one when it
// reports what closures capture and where parameters go. So with more, the
// object is compiled without that and the report comes from a second
// compilation at the same time: Result.Captures and Result.Leaks may have to
// wait for it. When ctx ends, so do the compilers.
func (b *Builder) Compile(ctx context.Context, dir, outDir string, overrides map[string]string, cores int) (*Result, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		// Editors that format on save write a file twice. What was compiled
		// may be the first version, or a file that was not complete yet.
		res, sources, err := b.compile(ctx, abs, outDir, overrides, cores)
		if ctx.Err() != nil {
			if err == nil {
				res.Captures()
			}
			return nil, ctx.Err()
		}
		if try == 3 || sources == nil || unchanged(sources) {
			return res, err
		}
		if err == nil {
			res.Captures()
		}
	}
}

// Current reports whether compiling the package again now would compile the
// same files.
func (b *Builder) Current(res *Result) bool {
	// If go list ran while files changed, its answer is not kept.
	return b.lookup(res.info.dir) == res.info && res.Unchanged()
}

// Unchanged reports whether the package's files still have the contents that
// were compiled. There may be more files by now.
func (r *Result) Unchanged() bool {
	return unchanged(r.sources) && (r.Asm == "" || r.Asm == Stamp(r.info.asmFiles()))
}

// asmFiles returns the paths of the package's assembly files.
func (i *pkgInfo) asmFiles() []string {
	var files []string
	for _, f := range i.sFiles {
		files = append(files, FS.Actual(filepath.Join(i.dir, f)))
	}
	return files
}

// readAll returns the contents of files by path.
func readAll(files []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, f := range files {
		data, err := ReadFile(f)
		if err != nil {
			return nil, err
		}
		out[f] = data
	}
	return out, nil
}

// writeAll writes the contents of files, by path, to dir under other names, and
// returns the new paths.
func writeAll(dir string, names, files []string, contents map[string][]byte) ([]string, error) {
	var out []string
	for i, f := range files {
		c := filepath.Join(dir, names[i])
		if err := os.WriteFile(c, contents[f], 0o600); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// unchanged reports whether the files still have the contents readAll read.
func unchanged(sources map[string][]byte) bool {
	for f, was := range sources {
		if data, err := ReadFile(f); err != nil || !bytes.Equal(data, was) {
			return false
		}
	}
	return true
}

// CompileError holds the compiler's messages.
type CompileError struct {
	Msg         string // to show: its paths are relative to the working directory
	Diagnostics []Diagnostic
}

func (e *CompileError) Error() string { return "compile errors:\n" + e.Msg }

// compile also returns the sources as they were when it began, if it got to
// the point of compiling them.
func (b *Builder) compile(ctx context.Context, abs, outDir string, overrides map[string]string, cores int) (*Result, map[string][]byte, error) {
	info, listed, err := b.info(abs)
	if err != nil {
		return nil, nil, err
	}
	if info.swig {
		return nil, nil, &CgoError{info.importPath, "SWIG"}
	}
	res := &Result{Listed: listed, ImportPath: info.importPath, Imports: info.imports, Blank: info.blank, PkgPath: info.importPath, info: info}
	if info.name == "main" {
		res.PkgPath = "main"
	}
	var files []string
	for _, f := range info.goFiles {
		files = append(files, FS.Actual(filepath.Join(info.dir, f)))
	}
	sources, err := readAll(files)
	if err != nil {
		return nil, nil, err
	}
	asm, err := readAll(info.asmFiles())
	if err != nil {
		return nil, nil, err
	}
	res.sources = sources
	names, code := info.goFiles, sources // what is compiled
	if len(info.cgoFiles) > 0 {
		if names, files, code, err = b.withCgo(info, res, files, sources); err != nil {
			return nil, sources, err
		}
	}

	// A folder for each package: several are compiled at the same time.
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, nil, err
	}
	out, err := os.MkdirTemp(outDir, "pkg-")
	if err != nil {
		return nil, nil, err
	}
	copies := filepath.Join(out, "src")
	if err := os.Mkdir(copies, 0o700); err != nil {
		return nil, nil, err
	}
	if res.Files, err = writeAll(copies, names, files, code); err != nil {
		return nil, nil, err
	}
	asmFiles, err := writeAll(copies, info.sFiles, info.asmFiles(), asm)
	if err != nil {
		return nil, nil, err
	}
	src := b.sourceNames(info, copies)
	res.ImportCfg = filepath.Join(out, "importcfg")
	if err := writeImportCfg(res.ImportCfg, info, overrides); err != nil {
		return nil, nil, err
	}
	res.Object = filepath.Join(out, path.Base(info.importPath)+".o")
	args := append([]string{"tool", "compile", "-p", res.PkgPath, "-importcfg", res.ImportCfg}, b.patchFlags()...)
	if len(info.sFiles) > 0 {
		// Without the assembly functions' ABIs the compiler would call them
		// with the register ABI and pass them garbage.
		res.Asm = Stamp(asmFiles)
		symabis, err := b.symabis(info, asmFiles, res.PkgPath, out)
		if err != nil {
			if ce := (*CmdError)(nil); errors.As(err, &ce) {
				ce.Stderr = src.located(ce.Stderr)
			}
			return nil, nil, err
		}
		args = append(args, "-symabis", symabis)
	}
	if info.embedCfg != nil {
		file := filepath.Join(out, "embedcfg")
		if err := os.WriteFile(file, info.embedCfg, 0o600); err != nil {
			return nil, nil, err
		}
		args = append(args, "-embedcfg", file)
	}
	if info.lang != "" {
		args = append(args, "-lang="+info.lang) // same language rules (loop variables, ...) as the build
	}
	runOn := func(ctx context.Context, out io.Writer, files []string, flags ...string) error {
		args := slices.Concat(args, flags, files)
		c := exec.CommandContext(ctx, b.Go, args...)
		c.Dir = existing(abs)
		b.Flags.trace(c.Dir, b.Env, b.Go, args)
		// The go command passes the signal on to the compiler, which would
		// outlive it if it was killed.
		c.Cancel = func() error {
			if err := c.Process.Signal(syscall.SIGTERM); err != nil {
				return c.Process.Kill() // there are no signals on Windows
			}
			return nil
		}
		c.WaitDelay = 2 * time.Second
		c.Env = append(c.Environ(), b.Env...)
		c.Stdout, c.Stderr = out, out
		err := c.Run()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil // it is done, but left a process that holds the pipe
		}
		return err
	}
	run := func(out io.Writer, flags ...string) error { return runOn(ctx, out, res.Files, flags...) }
	res.Sources, res.Archives = src.named(code), info.archives.files
	res.Variant = func(ctx context.Context, sources func(string) (map[string][]byte, error), archives, overrides map[string]string, cores int) (string, error) {
		names := func(copies string) []string { return b.sourceNames(info, copies).flags() }
		run := func(out io.Writer, files []string, flags ...string) error {
			return runOn(ctx, out, files, append(flags, onCores(cores))...)
		}
		return variant(run, out, names, sources, &pkgInfo{importPath: info.importPath, archives: &archiveSet{archives}}, overrides)
	}
	t0 := time.Now()
	object := append(src.flags(), "-o", res.Object, onCores(cores))
	var msgs strings.Builder
	var reported func() (diff.Captures, diff.Leaks)
	if cores > 1 {
		reported = report(run, src, code, out)
		if err = run(&msgs, object...); err != nil {
			reported()
		}
	} else {
		var r diff.Report
		if err = run(&r, slices.Concat(src.flags(), []string{"-o", res.Object}, diff.ReportFlags)...); err != nil {
			err = run(&msgs, object...) // for the errors alone
		}
		caps, leaks := r.Parse(res.Sources)
		reported = func() (diff.Captures, diff.Leaks) { return caps, leaks }
	}
	res.Captures = func() diff.Captures { caps, _ := reported(); return caps }
	res.Leaks = func() diff.Leaks { _, leaks := reported(); return leaks }
	if err != nil {
		// Show the compiler's messages, as go build would, not the command.
		msg := strings.TrimSpace(asC(src.located(msgs.String())))
		if msg == "" {
			msg = err.Error()
		}
		return nil, sources, &CompileError{relPaths(msg, abs), ParseDiagnostics(msg, abs)}
	}
	res.Compile = time.Since(t0)
	return res, sources, nil
}

// report starts a compilation of sources only for what the compiler says about
// closures and parameters, and returns a function that waits for it.
func report(run func(out io.Writer, flags ...string) error, src sourceNames, sources map[string][]byte, out string) func() (diff.Captures, diff.Leaks) {
	type reports struct {
		caps  diff.Captures
		leaks diff.Leaks
	}
	done := make(chan reports, 1)
	go func() {
		var r diff.Report
		if err := run(&r, slices.Concat(src.flags(), []string{"-o", filepath.Join(out, "report.o")}, diff.ReportFlags)...); err != nil {
			done <- reports{} // unknown: closures keep their code
			return
		}
		caps, leaks := r.Parse(src.named(sources))
		done <- reports{caps, leaks}
	}()
	return sync.OnceValues(func() (diff.Captures, diff.Leaks) {
		r := <-done
		return r.caps, r.leaks
	})
}

// info returns what go list says about the package in dir, asking again if
// that may have changed, and how long that took.
func (b *Builder) info(dir string) (*pkgInfo, time.Duration, error) {
	if info := b.lookup(dir); info != nil {
		return info, 0, nil
	}
	t0 := time.Now()
	b.listing.Lock()
	defer b.listing.Unlock()
	if info := b.lookup(dir); info != nil {
		return info, time.Since(t0), nil // from the answer about another package
	}
	b.mu.Lock()
	info, root := b.cache[dir], b.root
	b.mu.Unlock()
	if info != nil && root != "" && !b.shared(info) {
		// The same goes for all packages. One answer has them all. If there
		// is none, or not what this package needs, the next one tells.
		if _, err := b.list(root); err == nil {
			if info := b.lookup(dir); info != nil {
				return info, time.Since(t0), nil
			}
		}
	}
	info, err := b.list(dir)
	return info, time.Since(t0), err
}

// lookup returns the info kept for dir if it still holds.
func (b *Builder) lookup(dir string) *pkgInfo {
	b.mu.Lock()
	info := b.cache[dir]
	b.mu.Unlock()
	if info == nil || !b.shared(info) {
		return nil
	}
	if s, err := sourceStamp(dir); err != nil || s != info.stamp {
		return nil
	}
	return info
}

// CacheDir returns the folder hgo keeps its files in from one run to the
// next, creating it if needed: hotgraft in the user's cache folder. Without
// one (no home folder, as in some containers) it is in the temp folder,
// which others may share. What is in it ends up in the program, so there it
// must be private to the user.
func CacheDir() (string, error) {
	if d, err := os.UserCacheDir(); err == nil {
		d = filepath.Join(d, "hotgraft")
		if err := os.MkdirAll(d, 0o700); err == nil {
			return d, nil
		}
	}
	d := filepath.Join(os.TempDir(), "hotgraft-cache")
	if uid := os.Getuid(); uid >= 0 {
		d += fmt.Sprintf("-%d", uid)
	}
	if err := proto.PrivateDir(d); err != nil {
		return "", fmt.Errorf("cache folder %w", err)
	}
	return d, nil
}

// listed is a package in go list's output.
type listed struct {
	ImportPath, Name, Dir, Export string
	GoFiles, CgoFiles, SFiles     []string
	CFiles, CXXFiles, MFiles      []string
	HFiles, FFiles, SysoFiles     []string
	SwigFiles, SwigCXXFiles       []string
	Imports                       []string
	EmbedPatterns, EmbedFiles     []string
	Module                        *struct {
		Main             bool
		GoVersion, GoMod string
	}
}

// compileFlags are the build flags that the program was built with.
func (b *Builder) compileFlags() []string {
	return append(slices.Clip(b.ListFlags), "-gcflags=all="+cmp.Or(b.GCFlags, "-l"))
}

// list asks go list about the package in dir and everything it imports. It
// keeps the answer for that package, and for the program's own packages it
// knew nothing about, or nothing that still holds.
func (b *Builder) list(dir string) (*pkgInfo, error) {
	t0 := time.Now()
	export, err := b.exportsArchives(dir)
	if err != nil {
		return nil, err
	}
	// Same compiler flags as the host's dev build, so these are the very
	// archives the host was linked from: patches may load code from them.
	flags := b.compileFlags()
	cwd, arg := PlaceOf(dir)
	args := append(append([]string{"list"}, flags...), "-deps",
		"-json=ImportPath,Name,Dir,Export,GoFiles,CgoFiles,SFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SysoFiles,SwigFiles,SwigCXXFiles,Imports,EmbedPatterns,EmbedFiles,Module")
	if export {
		args = append(args, "-export")
	}
	out, err := b.run(cwd, append(args, arg)...)
	if err != nil {
		var ce *CmdError
		if errors.As(err, &ce) {
			if err := buildError(ce.Stderr, cwd); err != nil {
				return nil, err
			}
		}
		return nil, err
	}
	files, own := map[string]string{}, map[string]string{}
	var pkgs []listed // the program's own; the one in dir is the last
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var p listed
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("build: parse go list: %w", err)
		}
		if p.Export != "" {
			files[p.ImportPath] = p.Export
		}
		if p.Module != nil && p.Module.Main {
			own[p.Dir] = p.ImportPath
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("%s is not a package of the main module", dir)
	}
	if !export {
		p := pkgs[len(pkgs)-1]
		imports := slices.DeleteFunc(slices.Clone(p.Imports), func(i string) bool { return i == "C" })
		if len(p.CgoFiles) > 0 {
			imports = append(imports, "runtime/cgo", "syscall") // in the code cgo generates
		}
		if files, err = (archives.Go{Cmd: b.Go, Flags: flags, Env: b.Env}).Linked(existing(p.Dir), imports); err != nil {
			var ge *archives.Error
			if errors.As(err, &ge) {
				if err := buildError(ge.Stderr, dir); err != nil {
					return nil, err
				}
			}
			return nil, err
		}
	}
	b.mu.Lock()
	linked := b.linked
	if b.archives == nil {
		b.archives = map[string]string{}
	}
	maps.Copy(b.archives, files)
	b.mu.Unlock()
	var stale []string
	for pkg, file := range linked {
		if now, ok := files[pkg]; ok && now != file && !slices.ContainsFunc(pkgs, func(p listed) bool { return p.ImportPath == pkg }) {
			stale = append(stale, pkg)
		}
	}
	if len(stale) > 0 {
		slices.Sort(stale)
		return nil, &DepsChanged{stale}
	}

	var last *pkgInfo
	set := &archiveSet{files}
	for i, p := range pkgs {
		b.mu.Lock()
		known := b.cache[p.Dir]
		b.mu.Unlock()
		if known != nil && i < len(pkgs)-1 && b.shared(known) {
			continue
		}
		info, err := b.newInfo(p)
		if err != nil {
			return nil, err
		}
		info.archives, info.own, last = set, own, info
		b.mu.Lock()
		if b.imports == nil {
			b.imports, b.embeds = map[string][]string{}, map[string]Embeds{}
		}
		b.imports[p.ImportPath] = info.imports
		b.embeds[p.Dir] = Embeds{p.EmbedPatterns, p.EmbedFiles}
		b.mu.Unlock()
		// Something saved since may not be in the answer: ask again then.
		if !changedSince(p.Dir, t0) {
			b.mu.Lock()
			if b.cache == nil {
				b.cache = map[string]*pkgInfo{}
			}
			b.cache[p.Dir] = info
			b.mu.Unlock()
		}
	}
	return last, nil
}

// buildError returns the compiler's messages in what the go command printed
// when it had to compile a package that is not in the build cache:
// "# example.com/app/store" and the messages. It returns nil if there are none.
func buildError(stderr, dir string) error {
	if !strings.HasPrefix(stderr, "# ") {
		return nil
	}
	_, msg, _ := strings.Cut(stderr, "\n")
	return &CompileError{strings.TrimSpace(msg), ParseDiagnostics(msg, dir)}
}

// exportsArchives reports whether go list -export names the archives. From Go
// 1.28 on it names files with type information only.
func (b *Builder) exportsArchives(dir string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.goVersion == "" {
		out, err := b.run(existing(dir), "env", "GOVERSION")
		if err != nil {
			return false, err
		}
		b.goVersion = strings.TrimSpace(out)
	}
	return exportsArchives(b.goVersion), nil
}

// exportsArchives is for a version as go env GOVERSION has it: go1.27.5,
// go1.28rc1, devel go1.29-1a2b3c4 or go1.28.1-X:jsonv2.
func exportsArchives(goVersion string) bool {
	_, v, _ := strings.Cut(goVersion, "go1.")
	if i := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		v = v[:i]
	}
	minor, err := strconv.Atoi(v)
	return err == nil && minor < 28
}

// newInfo takes from go list's answer what compiling the package needs.
func (b *Builder) newInfo(p listed) (*pkgInfo, error) {
	// Files that exist only in hgo's own overlay (its agent import) are not
	// compiled into patches: they never change, and patches need not import
	// the agent.
	goFiles := slices.DeleteFunc(p.GoFiles, func(f string) bool {
		_, err := FS.Stat(filepath.Join(p.Dir, f))
		return err != nil
	})
	info := &pkgInfo{importPath: p.ImportPath, name: p.Name, dir: p.Dir, goFiles: goFiles, sFiles: p.SFiles,
		lang: langVersion(cmp.Or(p.Module.GoVersion, "1.16")), cgoFiles: p.CgoFiles, swig: len(p.SwigFiles)+len(p.SwigCXXFiles) > 0}
	if len(p.CgoFiles) > 0 {
		// The C compiler gets the assembly files too.
		info.cFiles, info.sFiles = slices.Concat(p.CFiles, p.CXXFiles, p.MFiles, p.HFiles, p.FFiles, p.SFiles, p.SysoFiles), nil
	}
	var err error
	if info.imports, info.blank, err = parseImports(p.Dir, append(slices.Clone(goFiles), p.CgoFiles...)); err != nil {
		return nil, err
	}
	info.imports = slices.DeleteFunc(info.imports, func(i string) bool { return i == "C" })
	if info.stamp, err = sourceStamp(p.Dir); err != nil {
		return nil, err
	}
	if p.Module.GoMod != "" {
		info.modFiles = append(info.modFiles, p.Module.GoMod, strings.TrimSuffix(p.Module.GoMod, ".mod")+".sum")
	}
	for _, kv := range b.Env {
		if w, ok := strings.CutPrefix(kv, "GOWORK="); ok && w != "off" {
			info.modFiles = append(info.modFiles, w)
		}
	}
	info.modStamp = Stamp(info.modFiles)
	if len(p.EmbedPatterns) > 0 {
		if info.embedCfg, err = embedConfig(p.Dir, p.EmbedPatterns, p.EmbedFiles); err != nil {
			return nil, err
		}
	}
	return info, nil
}

// changedSince reports whether a file was added to, removed from or changed
// in dir since t.
func changedSince(dir string, t time.Time) bool {
	if fi, err := FS.Stat(dir); err != nil || !fi.ModTime().Before(t) {
		return true
	}
	ents, err := FS.ReadDir(dir)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(ents, func(e os.DirEntry) bool {
		fi, err := e.Info()
		return err != nil || !e.IsDir() && !fi.ModTime().Before(t)
	})
}

// IsSource reports whether a file of this name can be one of the package's
// Go files. The go command leaves out names that start with "_" or "." (an
// editor's lock and backup files) and tests.
func IsSource(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && name[0] != '_' && name[0] != '.'
}

// Leftover reports whether a file or folder with this name is one that no
// program reads: the backup, swap and lock files that editors keep next to a
// file while it is open, and those of version control and the Finder. The go
// command embeds some of them; hotgraft acts as if they were not there, or
// each would be a change that needs a restart.
func Leftover(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".bzr", ".DS_Store":
		return true
	case "4913": // Vim tries whether it can write to the folder
		return true
	}
	return strings.HasSuffix(name, "~") || strings.HasPrefix(name, ".#") ||
		strings.HasPrefix(name, "#") && strings.HasSuffix(name, "#") ||
		strings.HasPrefix(name, ".") && len(name) > 4 && strings.HasPrefix(name[len(name)-4:], ".sw")
}

// sourceStamp hashes what the go command's answers about the package in dir
// depend on: which source files there are, their package names, build
// constraints, imports and embed patterns, and which files those patterns
// match. Editing a function leaves it alone.
func sourceStamp(dir string) (string, error) {
	ents, err := FS.ReadDir(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	var patterns []string
	for _, e := range ents {
		n := e.Name()
		switch ext := filepath.Ext(n); {
		case e.IsDir() || n[0] == '_' || n[0] == '.':
			continue
		case IsC(n) && ext != ".s":
			fmt.Fprintf(h, "%q\n", n)
			continue
		case ext != ".s" && !IsSource(n):
			continue
		}
		data, err := FS.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q\n", n)
		if filepath.Ext(n) == ".s" {
			// Assembly has build constraints too.
		} else if af, err := parser.ParseFile(token.NewFileSet(), n, data, parser.ImportsOnly); err != nil {
			fmt.Fprintf(h, "%v\n", err) // go list has an error to report
		} else {
			fmt.Fprintf(h, "package %s\n", af.Name.Name)
			for _, imp := range af.Imports {
				fmt.Fprintf(h, "import %s\n", imp.Path.Value)
			}
		}
		for l := range bytes.Lines(data) {
			l = bytes.TrimSpace(l)
			switch {
			case bytes.HasPrefix(l, []byte("//go:build ")), bytes.HasPrefix(l, []byte("// +build ")), bytes.HasPrefix(l, []byte("//+build ")):
				fmt.Fprintf(h, "%s\n", l)
			case bytes.HasPrefix(l, []byte("//go:embed ")):
				fmt.Fprintf(h, "%s\n", l)
				patterns = append(patterns, embedPatterns(string(l[len("//go:embed "):]))...)
			}
		}
	}
	for _, pat := range patterns {
		matches, err := fs.Glob(FS.Dir(dir), strings.TrimPrefix(pat, "all:"))
		if err != nil {
			continue // go list reports it
		}
		for _, m := range matches {
			// Every file under it, also those the go command leaves out.
			_ = fs.WalkDir(FS.Dir(dir), m, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && !Leftover(d.Name()) {
					fmt.Fprintf(h, "%q\n", p)
				}
				return nil
			})
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// embedPatterns splits the arguments of a //go:embed line, which may be
// quoted.
func embedPatterns(args string) []string {
	var out []string
	for args = strings.TrimSpace(args); args != ""; args = strings.TrimSpace(args) {
		if q, err := strconv.QuotedPrefix(args); err == nil {
			args = args[len(q):]
			if s, err := strconv.Unquote(q); err == nil {
				out = append(out, s)
			}
			continue
		}
		end := strings.IndexFunc(args, unicode.IsSpace)
		if end < 0 {
			end = len(args)
		}
		out, args = append(out, args[:end]), args[end:]
	}
	return out
}

// parseImports returns the sorted, de-duplicated import paths of files, and
// those that all files import as _.
func parseImports(dir string, files []string) (imports, blank []string, err error) {
	fset := token.NewFileSet()
	named := map[string]bool{}
	for _, f := range files {
		file := FS.Actual(filepath.Join(dir, f))
		data, err := ReadFile(file)
		if err != nil {
			return nil, nil, err
		}
		af, err := parser.ParseFile(fset, file, data, parser.ImportsOnly)
		if err != nil {
			return nil, nil, err
		}
		for _, imp := range af.Imports {
			path, err := strconv.Unquote(imp.Path.Value) // "path" or `path`
			if err != nil {
				return nil, nil, err
			}
			imports = append(imports, path)
			if imp.Name == nil || imp.Name.Name != "_" {
				named[path] = true
			}
		}
	}
	slices.Sort(imports)
	imports = slices.Compact(imports)
	for _, path := range imports {
		if !named[path] {
			blank = append(blank, path)
		}
	}
	return imports, blank, nil
}

// Run runs a program in dir, with env added to the environment, and returns its
// output. The go command does not wait for a file in the middle of a save as
// ReadFile does, so if that is what it says, it runs again.
func Run(dir string, env []string, name string, args ...string) (string, error) {
	for t0, try := time.Now(), 1; ; try++ {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		if env != nil {
			cmd.Env = append(cmd.Environ(), env...) // with PWD=dir
		}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		// go list -e has the error in its output.
		if (saysInUse(errb.String()) || saysInUse(out.String())) && (try < 3 || time.Since(t0) < time.Second) {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if err != nil {
			return "", &CmdError{name + " " + args[0], err, errb.String(), dir}
		}
		return out.String(), nil
	}
}

// CmdError is a command that failed, with its messages.
type CmdError struct {
	Cmd    string
	Err    error
	Stderr string
	Dir    string // where it ran: paths in Stderr are relative to it
}

func (e *CmdError) Error() string {
	return fmt.Sprintf("%s: %v\n%s", e.Cmd, e.Err, strings.TrimSpace(e.Stderr))
}

func (e *CmdError) Unwrap() error { return e.Err }

// PackageFiles parses an importcfg into import path -> archive path.
func PackageFiles(importcfg string) (map[string]string, error) {
	data, err := os.ReadFile(importcfg)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, "packagefile "); ok {
			if pkg, file, ok := strings.Cut(rest, "="); ok {
				m[pkg] = file
			}
		}
	}
	return m, nil
}

// LinknamePackages returns the packages, of those in files (see PackageFiles),
// that define one of the symbols under another package's name. With
// go:linkname, runtime has the code of syscall.runtime_BeforeFork, and
// SymbolPackage says syscall.
func LinknamePackages(files map[string]string, syms []string) (pkgs []string) {
	names := map[string]bool{}
	for _, s := range syms {
		names[s] = true
	}
	for _, pkg := range slices.Sorted(maps.Keys(files)) {
		// An archive that can't be read has nothing to offer. The caller says
		// what is missing.
		if found, _ := goloader.Defines(files[pkg], names); slices.ContainsFunc(found, func(s string) bool { return SymbolPackage(s) != pkg }) {
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// SymbolPackage returns the import path of the package that defines a
// linker symbol: "crypto/sha1.(*digest).Write" -> "crypto/sha1",
// "type:strings.Builder" -> "strings". It returns "" for symbols that belong
// to no package (go:string.*, runtime-generated type helpers).
func SymbolPackage(sym string) string {
	sym = strings.TrimPrefix(sym, "type:")
	if strings.HasPrefix(sym, "go:") || strings.HasPrefix(sym, "type:") {
		return ""
	}
	// Pointer, slice, array, map and chan types name their element's
	// package: type:*strings.Builder, type:[]net/http.Header.
	for {
		switch {
		case strings.HasPrefix(sym, "*"):
			sym = sym[1:]
			continue
		case strings.HasPrefix(sym, "[]"):
			sym = sym[2:]
			continue
		case strings.HasPrefix(sym, "chan "):
			sym = sym[5:]
			continue
		case strings.HasPrefix(sym, "<-chan "):
			sym = sym[7:]
			continue
		case strings.HasPrefix(sym, "["):
			if i := strings.IndexByte(sym, ']'); i > 0 && strings.Trim(sym[1:i], "0123456789") == "" {
				sym = sym[i+1:]
				continue
			}
		}
		break
	}
	if strings.HasPrefix(sym, "map[") || strings.HasPrefix(sym, "func(") || strings.HasPrefix(sym, "struct {") ||
		strings.HasPrefix(sym, "interface {") || strings.HasPrefix(sym, "noalg.") {
		return ""
	}
	// The package path ends at the first '.' after its last '/'. Only look
	// before any '[' or '(': generic arguments and receivers hold paths too.
	end := len(sym)
	if i := strings.IndexAny(sym, "[("); i >= 0 {
		end = i
	}
	start := strings.LastIndexByte(sym[:end], '/') + 1
	i := strings.IndexByte(sym[start:], '.')
	if i <= 0 {
		return ""
	}
	// Symbol names escape some characters of the path (a dot in its last
	// element is %2e); import paths do not.
	pkg := sym[:start+i]
	if strings.Contains(pkg, "%") {
		if u, err := url.PathUnescape(pkg); err == nil {
			pkg = u
		}
	}
	return pkg
}

// relPaths shortens absolute file paths under dir in compiler output to
// paths relative to the working directory, as go build prints them.
func relPaths(msg, dir string) string {
	prefix := ""
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			prefix = rel + string(filepath.Separator)
		}
	}
	return strings.ReplaceAll(msg, dir+string(filepath.Separator), prefix)
}

// embedConfig builds the -embedcfg file go build gives the compiler for
// //go:embed: each pattern with the files it matches, and each file's path.
// go list reports the patterns and the final file list (after its rules on
// hidden files, modules and symlinks); the pattern-to-files map is rebuilt
// from them, without what editors leave there. The program may have been
// built with that, but a patch is compared with what hgo compiled before.
func embedConfig(dir string, patterns, files []string) ([]byte, error) {
	cfg := struct {
		Patterns map[string][]string
		Files    map[string]string
	}{map[string][]string{}, map[string]string{}}
	for _, f := range files {
		cfg.Files[f] = FS.Actual(filepath.Join(dir, f))
	}
	for _, pat := range patterns {
		matches, err := fs.Glob(FS.Dir(dir), strings.TrimPrefix(pat, "all:"))
		if err != nil {
			return nil, fmt.Errorf("embed pattern %q: %w", pat, err)
		}
		var list []string
		for _, rel := range matches {
			for _, f := range files {
				if f == rel || strings.HasPrefix(f, rel+"/") {
					list = append(list, f)
				}
			}
		}
		if some := slices.DeleteFunc(slices.Clone(list), func(f string) bool { return slices.ContainsFunc(strings.Split(f, "/"), Leftover) }); len(some) > 0 {
			list = some
		}
		slices.Sort(list)
		cfg.Patterns[pat] = slices.Compact(list)
	}
	return json.MarshalIndent(cfg, "", "\t")
}

// langVersion turns a go.mod go version ("1.21", "1.22.3", "1.27rc1") into
// the compiler's -lang value ("go1.21"), as go build does.
func langVersion(v string) string {
	if v == "" {
		return ""
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "go" + v
	}
	minor := parts[1]
	if i := strings.IndexFunc(minor, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		minor = minor[:i]
	}
	return "go" + parts[0] + "." + minor
}

// onCores returns the flag for a compiler that may use so many cores.
func onCores(n int) string { return fmt.Sprintf("-c=%d", max(1, min(n, runtime.GOMAXPROCS(0), 8))) }

// writeImportCfg writes the file that tells the compiler where the compiled
// packages are that the one info is about may import: overrides, then the
// ones go list reported.
func writeImportCfg(file string, info *pkgInfo, overrides map[string]string) error {
	var sb strings.Builder
	for _, pkg := range slices.Sorted(maps.Keys(info.archives.files)) {
		if pkg == info.importPath {
			continue
		}
		f := info.archives.files[pkg]
		if o, ok := overrides[pkg]; ok {
			f = o
		}
		fmt.Fprintf(&sb, "packagefile %s=%s\n", pkg, f)
	}
	return os.WriteFile(file, []byte(sb.String()), 0o600)
}

// symabis runs the assembler over files, the package's assembly, to list the
// ABIs of the functions they define, as go build does before compiling.
func (b *Builder) symabis(info *pkgInfo, files []string, pkgPath, outDir string) (string, error) {
	b.mu.Lock()
	defs := b.asmD
	b.mu.Unlock()
	if defs == nil {
		env, err := b.goEnv(existing(info.dir), "GOOS", "GOARCH", "GOAMD64", "GOARM64", "GOROOT")
		if err != nil {
			return "", err
		}
		defs = append([]string{"-I", filepath.Join(env["GOROOT"], "pkg", "include")}, asmDefines(env)...)
		b.mu.Lock()
		b.asmD = defs
		b.mu.Unlock()
	}
	// Assembly may include the go_asm.h the compiler writes; go build
	// creates it empty for this step too.
	if err := os.WriteFile(filepath.Join(outDir, "go_asm.h"), nil, 0o600); err != nil {
		return "", err
	}
	path := filepath.Join(outDir, "symabis")
	args := append([]string{"tool", "asm", "-p", pkgPath, "-I", outDir}, defs...)
	args = append(args, "-gensymabis", "-o", path)
	args = append(args, files...)
	if _, err := b.run(existing(info.dir), args...); err != nil {
		return "", err
	}
	return path, nil
}

// ExportData returns the export data (the __.PKGDEF member) of a compiled
// package archive or object: what importers of the package compile against.
func ExportData(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const magic = "!<arch>\n"
	hdr := make([]byte, 60)
	if n, _ := f.ReadAt(hdr, 0); !bytes.HasPrefix(hdr[:n], []byte(magic)) {
		return nil, fmt.Errorf("build: %s is not an archive", file)
	}
	// It comes first. The code after it can be much larger.
	for off := int64(len(magic)); ; {
		if _, err := f.ReadAt(hdr, off); err != nil {
			return nil, fmt.Errorf("build: %s has no export data", file)
		}
		var size int64
		if _, err := fmt.Sscan(strings.TrimSpace(string(hdr[48:58])), &size); err != nil || size < 0 {
			return nil, fmt.Errorf("build: %s: bad archive header", file)
		}
		if strings.TrimSpace(string(hdr[:16])) == "__.PKGDEF" {
			data, err := io.ReadAll(io.NewSectionReader(f, off+60, size))
			if err == nil && int64(len(data)) != size {
				err = fmt.Errorf("build: %s ends too early", file)
			}
			return data, err
		}
		off += 60 + size + size%2
	}
}

// Stamp summarizes the contents of files (hgo rewrites its copies of go.mod
// on every start, so modification times would not do).
func Stamp(files []string) string {
	h := sha256.New()
	for _, f := range files {
		data, err := ReadFile(f)
		if err != nil {
			data = []byte("-")
		}
		fmt.Fprintf(h, "%d:", len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

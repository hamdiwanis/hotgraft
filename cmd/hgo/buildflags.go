package main

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/goloader"
)

// buildFlags are the flags of go build that hgo takes too, from its own command
// line and from GOFLAGS. Each of them either has the effect it has with go
// build, in the first build and in every patch after it, or is refused.
//
// hgo cannot leave GOFLAGS to the go command: go build would put hgo's own
// -ldflags and -gcflags in the place of those there, go list would read flags
// like -json that change what it prints, and the compiler, which hgo runs
// itself for a patch, never looks at it. So hgo reads GOFLAGS once, as the go
// command does, and passes on what is in it (read).
type buildFlags struct {
	dir    string            // -C
	given  []givenFlag       // on the command line; with those of GOFLAGS before them once read ran
	values map[string]string // the last value of each, which counts
	linked []string          // the variables that -ldflags -X sets, as symbols
	names  bool              // hgo -v: name the packages that are built, as go build -v does
	other  map[string]string // for hgo test: the flags of go test in GOFLAGS
	test   bool              // for a test binary

	structs           bool // hgo -struct-fields
	embeds            bool // hgo -live-embeds
	debug, debugGiven bool // hgo -debug, or -gcflags with -N; the first was on the command line
}

type givenFlag struct {
	kind      flagKind
	value     string
	inGoflags bool
}

// flagKind says how hgo treats a flag of go build.
type flagKind struct {
	name    string
	boolean bool
	use     int
	why     string // for refused and unless
	unless  func(value string) bool
}

const (
	everywhere = iota // for every go build and go list of the program
	inBuild           // for go build only
	byHgo             // hgo carries it out itself, or changes it first
	refused
)

const uninstrumented = "patches would not be instrumented"

// goBuildFlags are all flags in go help build of Go 1.25 to 1.28, and those
// that go run adds.
var goBuildFlags = []flagKind{
	{name: "a", boolean: true, use: byHgo},
	{name: "asan", boolean: true, use: refused, why: uninstrumented},
	{name: "asmflags", use: refused, why: "a change of assembly restarts the program, and hgo asks the assembler about functions without these flags"},
	{name: "buildmode", use: refused, why: "hgo can only patch a normal executable", unless: defaultBuildmode},
	{name: "buildvcs", boolean: true, use: everywhere}, // go list asks git too
	{name: "compiler", use: refused, why: "patches are made with the gc compiler", unless: is("gc")},
	{name: "cover", boolean: true, use: refused, why: uninstrumented},
	{name: "covermode", use: refused, why: uninstrumented},
	{name: "coverpkg", use: refused, why: uninstrumented},
	{name: "exec", use: refused, why: "hgo patches the process that it starts itself"},
	{name: "gccgoflags", use: refused, why: "patches are made with the gc compiler"},
	{name: "gcflags", use: refused, why: "hgo has to choose the compiler's flags, the same for the program and every patch; for a debugger, use -debug", unless: onlyNL},
	{name: "installsuffix", use: everywhere},
	{name: "ldflags", use: byHgo},
	{name: "linkshared", boolean: true, use: refused, why: "hgo can only patch a normal executable"},
	{name: "mod", use: byHgo},
	{name: "modcacherw", boolean: true, use: everywhere},
	{name: "modfile", use: byHgo},
	{name: "msan", boolean: true, use: refused, why: uninstrumented},
	{name: "n", boolean: true, use: refused, why: "without a build there is nothing to run or patch; -x prints the commands and runs them"},
	{name: "o", use: byHgo},
	{name: "overlay", use: byHgo},
	{name: "p", use: everywhere},
	{name: "pgo", use: refused, why: "hgo turns inlining off, and with it most of what a profile does", unless: is("off")},
	{name: "pkgdir", use: everywhere},
	{name: "race", boolean: true, use: refused, why: "patches would not be race-instrumented; use go run -race for race testing"},
	{name: "tags", use: everywhere},
	{name: "toolexec", use: refused, why: "hgo runs the compiler itself for a patch, which would not go through the command"},
	{name: "trimpath", boolean: true, use: everywhere},
	{name: "work", boolean: true, use: byHgo},
	{name: "x", boolean: true, use: inBuild},
}

// goflagsOnly are flags of go build that hgo run has with a meaning of its own,
// and those that go help build leaves out.
var goflagsOnly = []flagKind{
	{name: "debug-actiongraph", use: inBuild},
	{name: "debug-runtime-trace", use: inBuild},
	{name: "debug-trace", use: inBuild},
	{name: "json", boolean: true, use: refused, why: "hgo has to read what the go command prints; hgo run -json writes events"},
	{name: "v", boolean: true, use: inBuild},
}

func is(want string) func(string) bool { return func(v string) bool { return v == want } }

// defaultBuildmode reports whether mode is what go build does by default.
func defaultBuildmode(mode string) bool {
	switch runtime.GOOS {
	case "darwin", "windows":
		return mode == "default" || mode == "pie"
	}
	return mode == "default" || mode == "exe"
}

// onlyNL reports whether the compiler flags are none but -l, which hgo gives
// the compiler anyway, for all packages, and -N, which is -debug.
func onlyNL(v string) bool {
	_, flags, err := perPackage(v)
	return err == nil && !slices.ContainsFunc(flags, func(f string) bool { return f != "-l" && f != "--l" && !turnsOff(f) })
}

// turnsOff reports whether the compiler flag f turns off optimizations.
func turnsOff(f string) bool { return f == "-N" || f == "--N" }

// unoptimized reports whether the -gcflags turn off optimizations, for the main
// package or for others. For each package the last value that names it counts.
// hgo builds them all alike.
func unoptimized(given []givenFlag) bool {
	main, others := false, false
	for _, g := range given {
		if g.kind.name != "gcflags" {
			continue
		}
		pattern, flags, _ := perPackage(g.value)
		off := slices.ContainsFunc(flags, turnsOff)
		switch pattern {
		case "":
			main = off
		case "all":
			main, others = off, off
		default:
			others = others || off
		}
	}
	return main || others
}

// perPackage splits the value of -ldflags or -gcflags, as the go command does,
// into the pattern of the packages it is for ("" without one) and the flags.
func perPackage(v string) (pattern string, flags []string, err error) {
	v = strings.TrimSpace(v)
	if v != "" && v[0] != '-' {
		var ok bool
		if pattern, v, ok = strings.Cut(v, "="); !ok || pattern == "" {
			return "", nil, errors.New("missing =<value> in <pattern>=<value>")
		}
		pattern = strings.TrimSpace(pattern)
	}
	flags, err = splitQuoted(v)
	return pattern, flags, err
}

// splitQuoted splits s at spaces. An element can be in quotes, as in GOFLAGS
// and -ldflags; quotes further inside do not count.
func splitQuoted(s string) ([]string, error) {
	var out []string
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			return out, nil
		}
		if q := s[0]; q == '"' || q == '\'' {
			end := strings.IndexByte(s[1:], q)
			if end < 0 {
				return nil, fmt.Errorf("unterminated %c string", q)
			}
			out, s = append(out, s[1:1+end]), s[end+2:]
			continue
		}
		end := strings.IndexAny(s, " \t\r\n")
		if end < 0 {
			end = len(s)
		}
		out, s = append(out, s[:end]), s[end:]
	}
}

// flagValue is a flag of go build on hgo's own command line.
type flagValue struct {
	f    *buildFlags
	kind flagKind
}

func (v flagValue) String() string   { return "" }
func (v flagValue) IsBoolFlag() bool { return v.kind.boolean }
func (v flagValue) Set(s string) error {
	return v.f.add(givenFlag{kind: v.kind, value: s})
}

// newBuildFlags adds the flags of go build to fs.
func newBuildFlags(fs *flag.FlagSet) *buildFlags {
	f := &buildFlags{}
	fs.StringVar(&f.dir, "C", "", "")
	for _, k := range goBuildFlags {
		fs.Var(flagValue{f, k}, k.name, "")
	}
	return f
}

// given reports whether the flag was on the command line.
func given(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

// buildFlagUsage describes the flags of go build that hgo takes.
const buildFlagUsage = `  -C, -a, -buildvcs, -installsuffix, -ldflags, -mod, -modcacherw, -modfile, -overlay,
  -p, -pkgdir, -tags, -trimpath, -work, -x
        as for go build; also those in GOFLAGS count
  -gcflags='all=-N -l'
        the same as -debug; hgo takes no other -gcflags
  -o FILE
        build the program to FILE, or into the folder FILE, and leave it there
`

// flagUsage prints the usage of a command with its own flags in fs and those
// of go build.
func flagUsage(fs *flag.FlagSet, line, build string) {
	w := fs.Output()
	fmt.Fprintf(w, "Usage: %s\n\n", line)
	own := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
	own.SetOutput(w)
	fs.VisitAll(func(f *flag.Flag) {
		if f.Usage != "" {
			own.Var(f.Value, f.Name, f.Usage)
			own.Lookup(f.Name).DefValue = f.DefValue
		}
	})
	own.PrintDefaults()
	fmt.Fprintf(w, "\nFlags of go build:\n%s", build)
}

func (f *buildFlags) add(g givenFlag) error {
	if g.kind.boolean && !(g.kind.name == "buildvcs" && g.value == "auto") {
		on, err := strconv.ParseBool(g.value)
		if err != nil {
			return errors.New("it must be true or false")
		}
		g.value = strconv.FormatBool(on)
	}
	f.given = append(f.given, g)
	return nil
}

// read changes to the folder of -C, reads GOFLAGS, whose flags the command line
// overrides, and checks all flags. Paths are made absolute, since hgo runs the
// go command in other folders.
//
// From then on, the go commands hgo runs see a GOFLAGS that says nothing new.
// The program and the command of -on-patch get the user's (userEnv).
func (f *buildFlags) read(goBin string) error {
	if f.dir != "" {
		if err := os.Chdir(f.dir); err != nil {
			return fmt.Errorf("-C: %w", err)
		}
		if wd, err := os.Getwd(); err == nil {
			_ = os.Setenv("PWD", wd)
		}
	}
	goflags, err := goOutput(goBin, ".", nil, "env", "GOFLAGS") // also what go env -w set
	if err != nil {
		return err
	}
	line := f.given
	f.given = nil
	if err := f.readGoflags(goBin, strings.TrimSpace(goflags)); err != nil {
		return err
	}
	f.given = append(f.given, line...)
	if f.debugGiven && !f.debug { // overrides GOFLAGS
		f.debug = unoptimized(line)
	} else {
		f.debug = f.debug || unoptimized(f.given)
	}
	if err := f.check(); err != nil {
		return err
	}
	hideGoflags()
	return nil
}

// readGoflags reads the flags of go build in goflags. It leaves out those of
// other commands, as go build does.
func (f *buildFlags) readGoflags(goBin, goflags string) error {
	list, err := splitQuoted(goflags)
	if err != nil {
		return fmt.Errorf("GOFLAGS: %w", err)
	}
	other := false
	for _, s := range list {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(s, "-"), "-"), "=")
		if t := slices.IndexFunc(testFlags, func(k testFlag) bool { return k.name == name }); f.other != nil && t >= 0 && s[0] == '-' {
			if !hasValue && !testFlags[t].boolean {
				return fmt.Errorf("GOFLAGS: flag needs an argument: -%s", name)
			}
			f.other[name] = value
			if !hasValue {
				f.other[name] = "true"
			}
			continue
		}
		i := slices.IndexFunc(goBuildFlags, func(k flagKind) bool { return k.name == name })
		j := slices.IndexFunc(goflagsOnly, func(k flagKind) bool { return k.name == name })
		g := givenFlag{value: value, inGoflags: true}
		switch {
		case i >= 0 && s[0] == '-':
			g.kind = goBuildFlags[i]
		case j >= 0 && s[0] == '-':
			g.kind = goflagsOnly[j]
		default:
			other = true
			continue
		}
		if !hasValue && !g.kind.boolean {
			return fmt.Errorf("GOFLAGS: flag needs an argument: -%s", name)
		}
		if !hasValue {
			g.value = "true"
		}
		if err := f.add(g); err != nil {
			return fmt.Errorf("GOFLAGS: invalid value %q for flag -%s: %w", g.value, name, err)
		}
	}
	if other {
		// Mistakes are for the go command to find.
		if _, err := goOutput(goBin, ".", nil, "version"); err != nil {
			return err
		}
	}
	return nil
}

// check refuses what hgo cannot do, and sets f.values.
func (f *buildFlags) check() error {
	f.values = map[string]string{}
	last := map[string]givenFlag{}
	refuse := func(g givenFlag) error {
		name := "-" + g.kind.name
		if !g.kind.boolean {
			name += "=" + g.value
		}
		if g.inGoflags {
			return fmt.Errorf("GOFLAGS has %s, which is not supported: %s", name, g.kind.why)
		}
		return fmt.Errorf("%s is not supported: %s", name, g.kind.why)
	}
	for _, g := range f.given {
		f.values[g.kind.name], last[g.kind.name] = g.value, g
		// Each -gcflags can be for other packages.
		if g.kind.name == "gcflags" && !g.kind.unless(g.value) {
			return refuse(g)
		}
	}
	for _, g := range f.given {
		g = last[g.kind.name]
		if g.kind.use == refused && !(g.kind.boolean && g.value == "false") && !(g.kind.unless != nil && g.kind.unless(g.value)) {
			return refuse(g)
		}
	}
	for _, name := range []string{"modfile", "overlay", "pkgdir"} {
		if v := f.values[name]; v != "" {
			abs, err := filepath.Abs(v)
			if err != nil {
				return err
			}
			f.values[name] = abs
		}
	}
	return f.checkLdflags()
}

// checkLdflags looks at the user's flags for the linker.
func (f *buildFlags) checkLdflags() error {
	pattern, flags, err := perPackage(f.values["ldflags"])
	if err != nil {
		return fmt.Errorf("-ldflags: %w", err)
	}
	if pattern != "" && pattern != "all" {
		return fmt.Errorf("-ldflags=%s is not supported: hgo links only the main package; leave out the pattern %s", f.values["ldflags"], pattern)
	}
	for i, l := range flags {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(l, "-"), "-"), "=")
		switch name {
		case "s":
			if value != "false" && value != "0" {
				warn("-s is ignored: patching needs the symbol table")
			}
		case "w":
			if f.debug && value != "false" && value != "0" {
				warn("-w is ignored: -debug keeps the debug information")
			}
		case "asan", "buildmode", "linkshared", "msan", "race":
			return fmt.Errorf("-%s in -ldflags is not supported: hgo can only patch a normal executable", name)
		case "X":
			if !hasValue && i+1 < len(flags) {
				value = flags[i+1]
			}
			// path.name=value; the path can have dots.
			v, _, _ := strings.Cut(value, "=")
			if dot := strings.LastIndexByte(v, '.'); dot > 0 {
				f.linked = append(f.linked, goloader.PathToPrefix(v[:dot])+v[dot:])
			}
		}
	}
	return nil
}

// ldflags are the flags for the linker: the user's, and what patching needs.
// The last of several counts, so hgo's are at the end.
func (f *buildFlags) ldflags() string {
	own := " -checklinkname=0 -s=false"
	if f.debug {
		own += " -w=false"
	}
	if f.test {
		own += " -X=" + testBinaryVar + "=1"
	}
	return "-ldflags=" + strings.TrimSpace(strings.TrimSpace(f.values["ldflags"])+own)
}

// gcflags are the flags for the compiler, for all packages.
func (f *buildFlags) gcflags() string {
	if f.debug {
		return "-N " + build.DevGCFlags
	}
	return build.DevGCFlags
}

// testBinaryVar is what testing.Testing looks at. go test sets it.
const testBinaryVar = "testing.testBinary"

// common are the flags that every go build and go list of the program gets.
func (f *buildFlags) common() []string { return f.having(everywhere) }

// building are the flags that only go build gets. first is set for the first
// build of the run: -a compiles everything anew, and the later builds take that
// from the cache.
func (f *buildFlags) building(first bool) []string {
	flags := f.having(inBuild)
	if f.names && f.values["v"] == "" {
		flags = append(flags, "-v")
	}
	if f.on("work") {
		flags = append(flags, "-work")
	}
	if first && f.on("a") {
		flags = append(flags, "-a")
	}
	return flags
}

func (f *buildFlags) having(use int) []string {
	var flags []string
	for _, kinds := range [][]flagKind{goBuildFlags, goflagsOnly} {
		for _, k := range kinds {
			if v, ok := f.values[k.name]; ok && k.use == use {
				flags = append(flags, "-"+k.name+"="+v)
			}
		}
	}
	return flags
}

// on reports whether the boolean flag is set.
func (f *buildFlags) on(name string) bool { return f.values[name] == "true" }

// devOptions are the flags for prepareDevBuild.
func (f *buildFlags) devOptions() devOptions {
	return devOptions{Flags: f.common(), Mod: f.values["mod"], ModFile: f.values["modfile"], Overlay: devOverlay{file: f.values["overlay"]}}
}

// forPatches are the flags that hgo carries out itself when it compiles a
// package.
func (f *buildFlags) forPatches() build.Flags {
	b := build.Flags{Trimpath: f.on("trimpath"), LinkVars: f.linked}
	if f.test {
		b.LinkVars = append(slices.Clip(b.LinkVars), testBinaryVar)
	}
	b.P, _ = strconv.Atoi(f.values["p"])
	if f.on("x") {
		b.X = os.Stderr
	}
	return b
}

// output returns the file to build the program of the package in dir to:
// that of -o, or one in tmp.
func (f *buildFlags) output(tmp, dir string) (string, error) {
	name := filepath.Base(dir) + exeSuffix()
	o := f.values["o"]
	if o == "" {
		return filepath.Join(tmp, "bin", name), nil
	}
	folder := os.IsPathSeparator(o[len(o)-1])
	file, err := filepath.Abs(o)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(file); err == nil && fi.IsDir() || folder {
		file = filepath.Join(file, name)
	}
	return file, nil
}

// userVars are the environment variables that hgo has other values of, for the
// go commands it runs, as NAME=value of what it was started with, or "" for
// those that were not set.
var userVars = map[string]string{}

// hideVar sets an environment variable for the go commands that hgo runs, but
// not for the user's program.
func hideVar(name, value string) {
	if _, again := userVars[name]; !again {
		userVars[name] = ""
		if old, ok := os.LookupEnv(name); ok {
			userVars[name] = name + "=" + old
		}
	}
	_ = os.Setenv(name, value)
}

// hideGoflags sets a GOFLAGS that changes nothing for the go commands that hgo
// runs. An empty one would not do: the go command then looks at what go env -w
// set.
func hideGoflags() { hideVar("GOFLAGS", "-pgo=off") }

// userEnv is the environment that hgo was started with, for a command that is
// not a go command of hgo's own. As without it, PWD is the command's folder.
func userEnv(c *exec.Cmd) []string {
	env := slices.DeleteFunc(c.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, hidden := userVars[name]
		return hidden
	})
	for _, name := range slices.Sorted(maps.Keys(userVars)) {
		if old := userVars[name]; old != "" {
			env = append(env, old)
		}
	}
	return env
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func patchCmd(args []string) error {
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	pid := fs.Int("pid", 0, "process id of the running program")
	funcs := fs.String("funcs", "", "comma-separated functions to patch (default: detect changes)")
	goBin := fs.String("go", "go", "go command; must be the toolchain the program was built with")
	flags := &buildFlags{} // of GOFLAGS
	fs.BoolVar(&flags.debug, "debug", false, "the program was built with -gcflags='all=-N -l': compile the patch like that")
	fs.BoolVar(&verbose, "v", verbose, "print timings, loaded packages and code pool use")
	_ = fs.Parse(args)
	if *pid == 0 || fs.NArg() != 1 {
		usage()
	}
	flags.debugGiven = given(fs, "debug")
	if err := flags.read(*goBin); err != nil {
		return err
	}
	opts := flags.devOptions()
	if err := opts.Overlay.read(); err != nil {
		return err
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "hotgraft-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	s := &session{pid: *pid, instance: new(string), builder: &build.Builder{Go: *goBin, GCFlags: "-l", ListFlags: opts.flags(), Flags: flags.forPatches()}, dir: dir}
	if flags.debug {
		s.builder.GCFlags = "-N -l"
	}
	if s.base, err = s.cachedBasePath(); err != nil {
		return err
	}
	s.load()
	if *funcs == "" {
		if _, err := os.Stat(s.base); err != nil {
			return errors.New("no baseline for this process (an earlier hgo patch of it records one): pass -funcs")
		}
	}
	c, err := s.compile(context.Background(), tmp, nil, min(flags.forPatches().Jobs(), runtime.GOMAXPROCS(0)))
	if err != nil {
		return err
	}
	defer c.res.Captures() // uses tmp until it is done
	d := &diff.Result{Changed: strings.Split(*funcs, ",")}
	types := c.genericTypes()
	if *funcs == "" {
		if why, _ := s.types.changed(types, func(string) string { return c.res.PkgPath }, false); len(why) > 0 {
			return needsRestart(why...)
		}
		if d, err = s.check(c); err != nil {
			return err
		}
		left, why := escapes([]edit{{c, d}}, []diff.Remains{s.remains})
		for _, f := range slices.Sorted(maps.Keys(left)) {
			// The program's agent may be older, and not look.
			why = append(why, strings.Replace(left[f], stillThere, ", which may be running", 1))
		}
		if c.res.PkgPath != "main" && weaker(s.base, c.res.Object) {
			why = append(why, "functions of "+shortName(c.res.PkgPath)+" now keep what callers in other packages, compiled before, may have on their stacks")
		}
		if len(why) > 0 {
			return needsRestart(why...)
		}
		s.methods.add(d.Methods)
		k := known{pid: s.pid, instance: *s.instance, archives: s.builder.Archives(), own: map[string]string{c.res.ImportPath: c.res.Object}}
		k.linked = func(pkg string) bool { return !slices.Contains(c.init, pkg) } // those may be new
		k.all = c.res.PkgPath == "main"                                           // nothing imports that
		if err := s.methods.check(k); err != nil {
			return err
		}
		if (edit{c, d}).quiet() {
			return errors.New("no function bodies changed")
		}
		if c.res.PkgPath == "main" {
			err = checkValues(edit{c, d}, d.Values, []edit{{c, d}}, []*session{s}, nil)
		} else if len(d.Values) > 0 {
			// Those that import the package are not known here.
			err = needsRestart("initial value changed, and other packages may have used the old one at startup: " + names(varsOf(d)))
		}
		if err != nil {
			return err
		}
	}
	t0 := time.Now()
	patched, vars, _, err := apply([]edit{{c, d}}, []string{c.res.PkgPath}, nil, nil, nil)
	if err != nil {
		if bp := (*breakpointError)(nil); errors.As(err, &bp) {
			err = fmt.Errorf("%w\nclear it and run hgo patch again", err)
		}
		return err
	}
	s.types.add(types)
	if err := s.save(); err != nil {
		return err
	}
	if len(patched)+len(vars) == 0 {
		return errors.New("no function bodies changed")
	}
	done("patched %s · %s", names(slices.Concat(patched, vars)), ms(time.Since(t0)+c.res.Compile))
	kept(d.Kept)
	return nil
}

// session patches one package into one running process and keeps the last
// object it patched (or the baseline) to find changed functions.
type session struct {
	pid        int
	instance   *string // proto.Response.Instance of the program, once it has a patch; shared by its sessions
	dir        string
	builder    *build.Builder
	base       string            // object matching the code now running; "" if unknown
	sources    map[string][]byte // of the running code (build.Result.Sources); nil if unknown
	archives   map[string]string // build.Result.Archives of the running code
	cgo        bool              // changes restart instead of patching, for how the package uses cgo
	cgoWhy     string            // the reason (build.CgoError)
	importPath string
	pkgPath    string                    // as in build.Result: main for the main package
	imports    []string                  // import paths, from the last compilation
	sigs       map[string]string         // signatures of the functions the process has
	locals     map[string]diff.LocalType // and of its types declared inside functions, the numbers
	consts     diff.Constants            // of the running code, and what they were earlier in the process
	gone       diff.Gone                 // what else it has that the running code no longer declares
	api        string                    // diff.API of the running code
	captures   func() diff.Captures      // what the closures of the running code capture; nil if unknown
	leaks      func() diff.Leaks         // where the parameters of its functions go; nil if unknown
	remains    diff.Remains              // what code older than the running code calls
	asm        string                    // build.Result.Asm of the running code
	c          string                    // and C
	added      bool                      // new to the program: there is no running code yet
	aside      bool                      // saved when the program no longer imported it (runner.setAside)
	blank      []string                  // packages the running code imports as _ for what their init does
	methods    methodSets                // for hgo patch; hgo run has one for all packages
	interrupts <-chan os.Signal          // signals for hgo run: they end a wait for the agent
	debugInfo  *debugInfo                // nil without hgo run -debug; shared by its sessions
	imported   map[string]bool           // the import paths of everything it imports, or did earlier in the process
	pointers   diff.Pointers             // in its code, or in what was its code earlier in the process
	links      *diff.Links               // of base, for startupOnly; nil until it needs them
	patched    map[string]bool           // the functions that it did not start with (hgo patch doesn't need them)
	behind     map[string]bool           // the variables that earlier code uses which can still run (diff.Result.Behind)
	generics   *diff.Generics            // the generic types of the running code
	types      genericTypes              // for hgo patch; hgo run has one for all packages
	structs    *pastCode                 // nil without -struct-fields
}

// cachedBasePath is where hgo patch keeps the object of what it last patched
// into a process, from one run to the next.
func (s *session) cachedBasePath() (string, error) {
	cache, err := build.CacheDir()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", s.pid, s.dir)))
	return filepath.Join(cache, "base-"+hex.EncodeToString(h[:8])+".o"), nil
}

// saved is what hgo patch keeps next to that object.
type saved struct {
	Sigs     map[string]string
	Locals   map[string]diff.LocalType
	Captures diff.Captures
	Gone     diff.Gone
	Asm, C   string
	Instance string
	Blank    []string
	Methods  map[string]methodSet
	Leaks    diff.Leaks
	Remains  diff.Remains
	Pointers diff.Pointers
	Behind   map[string]bool
	Consts   diff.Constants
	Types    genericTypes
}

// save records what the running code was compiled from for the next hgo patch.
func (s *session) save() error {
	var caps diff.Captures
	if s.captures != nil {
		caps = s.captures()
	}
	var leaks diff.Leaks
	if s.leaks != nil {
		leaks = s.leaks()
	}
	data, err := json.Marshal(saved{s.sigs, s.locals, caps, s.gone, s.asm, s.c, *s.instance, s.blank, s.methods.types, leaks, s.remains, s.pointers, s.behind, s.consts, s.types})
	if err != nil {
		return err
	}
	return os.WriteFile(s.base+".json", data, 0o600)
}

// load reads what save recorded, if anything. If it was for another program,
// which had the same process id, it is removed.
func (s *session) load() {
	var v saved
	if data, err := os.ReadFile(s.base + ".json"); err == nil && json.Unmarshal(data, &v) == nil {
		if v.Instance != "" {
			if now, err := instanceOf(s.pid, waitForDebugger); err == nil && now != v.Instance {
				_ = os.Remove(s.base)
				_ = os.Remove(s.base + ".json")
				return
			}
		}
		*s.instance = v.Instance
		s.sigs, s.locals, s.gone, s.asm, s.blank, s.methods.types = v.Sigs, v.Locals, v.Gone, v.Asm, v.Blank, v.Methods
		s.c = v.C
		s.pointers, s.behind, s.consts, s.types = v.Pointers, v.Behind, v.Consts, v.Types
		s.captures = func() diff.Captures { return v.Captures }
		s.leaks, s.remains = func() diff.Leaks { return v.Leaks }, v.Remains
	}
}

// compiled is a package compiled from the files now on disk, not yet
// patched in.
type compiled struct {
	s      *session
	res    *build.Result
	sigs   map[string]string
	locals map[string]diff.LocalType
	api    string
	// init lists the imports with something to do at startup that the program
	// was not linked with, or may not have been (see build.Builder.Linked).
	init []string
	// blank are the imports as _ with something to do at startup.
	blank []string
	// replaced is what the save replaces, over all packages; nil for hgo patch.
	replaced *diff.Replaced
	// same means that the source is as it was. It was compiled for what the
	// functions it calls now do with what it passes them.
	same bool
	// weaker is whether its importers have to be compiled for that (weaker).
	weaker   bool
	pointers diff.Pointers
	consts   diff.Constants
	generics *diff.Generics
	began    time.Time
	// against and deps are what it was compiled against: runner.against, and
	// the objects of the program's own packages it imports, by import path.
	against string
	deps    map[string]string
	cancel  func() // ends the compiler's report, if that is not needed
	// inits set new variables, and others again, in initObject: the same code as
	// in res.Object, and the functions for that.
	inits      []proto.Init
	initObject string
	// relayout is what the save does to types, over all packages; nil without
	// -struct-fields.
	relayout *diff.Relayout
	// embeds is the state of its embedded files (liveEmbeds.state), if they are to
	// be patched in, else "". files are those that changed, as runner.embedFiles
	// sets them.
	embeds string
	files  []string
}

// compile compiles the package into outDir. overrides are objects to compile
// against instead of the archives go list reports, by import path. ctx and
// cores are as in build.Builder.Compile.
func (s *session) compile(ctx context.Context, outDir string, overrides map[string]string, cores int) (*compiled, error) {
	t0 := time.Now()
	res, err := s.builder.Compile(ctx, s.dir, outDir, overrides, cores)
	if err != nil {
		return nil, err
	}
	c := &compiled{s: s, res: res, began: t0}
	if c.sigs, err = diff.Signatures(res.Files); err == nil {
		c.api, err = diff.API(res.Files)
	}
	if err == nil {
		c.locals, err = diff.LocalTypes(res.Files)
	}
	if err == nil {
		c.pointers, err = diff.PointersIn(res.Files)
	}
	if err == nil {
		c.consts, err = constantsIn(res)
	}
	if err == nil {
		c.generics, err = diff.ReadGenerics(res.Files)
	}
	if err == nil {
		err = c.findInit()
	}
	if err != nil {
		res.Captures() // uses outDir until it is done, and the caller removes that
		return nil, err
	}
	return c, nil
}

// export returns the export data of a package that c was compiled with.
func (c *compiled) export(pkgPath string) ([]byte, error) {
	files, err := build.PackageFiles(c.res.ImportCfg)
	if err != nil {
		return nil, err
	}
	return build.ExportData(files[pkgPath])
}

// constantsIn returns the constants of a package that was compiled.
func constantsIn(res *build.Result) (diff.Constants, error) {
	archives, err := build.PackageFiles(res.ImportCfg)
	if err != nil {
		return nil, err
	}
	return diff.ConstantsIn(res.Files, archives)
}

// findInit sets c.init and c.blank.
func (c *compiled) findInit() error {
	new := slices.DeleteFunc(slices.Clone(c.res.Imports), c.s.builder.Linked)
	if len(new) == 0 && len(c.res.Blank) == 0 {
		return nil
	}
	files, err := build.PackageFiles(c.res.ImportCfg)
	if err != nil {
		return err
	}
	for _, pkg := range slices.Compact(slices.Sorted(slices.Values(append(new, c.res.Blank...)))) {
		file, ok := files[pkg]
		if !ok {
			continue // unsafe
		}
		if has, err := build.HasInit(file, pkg); err != nil {
			return err
		} else if !has {
			continue
		}
		if !c.s.builder.Linked(pkg) {
			c.init = append(c.init, pkg)
		}
		if slices.Contains(c.res.Blank, pkg) {
			c.blank = append(c.blank, pkg)
		}
	}
	return nil
}

// baseline compiles the package as it is now and records it as running code.
func (s *session) baseline(ctx context.Context, outDir string, overrides map[string]string) error {
	c, err := s.compile(ctx, outDir, overrides, 1)
	if ce := (*build.CgoError)(nil); errors.As(err, &ce) {
		s.cgo, s.cgoWhy = true, ce.Error() // every change to it restarts the program
		return nil
	}
	if err != nil {
		return err
	}
	return s.accept(c, &diff.Result{})
}

// embedAgain makes the baseline again from the same code and the embedded files
// as they are now.
func (s *session) embedAgain(outDir string, overrides map[string]string) {
	c, err := s.compile(context.Background(), outDir, overrides, 1)
	if err == nil && copyFile(c.res.Object, s.base) == nil {
		s.links = nil
	}
}

// accept records c, compared with the code before it in d, as the code now
// running.
func (s *session) accept(c *compiled, d *diff.Result) error {
	if s.pointers != nil && s.pkgPath != "" && !s.added {
		// What ran until now counts later as well, and its object is gone then.
		types, err := diff.Instances(s.base, s.pkgPath)
		if err != nil {
			types = diff.Pointers{"*?": false} // can't tell
		}
		s.pointers.Merge(types)
	}
	if err := copyFile(c.res.Object, s.base); err != nil {
		return err
	}
	s.links = nil
	s.importPath, s.pkgPath, s.imports, s.api = c.res.ImportPath, c.res.PkgPath, c.res.Imports, c.api
	s.captures, s.leaks = c.res.Captures, c.res.Leaks
	s.asm, s.added, s.blank, s.generics = c.res.Asm, false, c.blank, c.generics
	s.c = c.res.C
	s.debugInfo.changed(s.pkgPath, s.base)
	s.structs.replaced(s.sources)
	s.sources, s.archives = c.res.Sources, c.res.Archives
	if s.sigs == nil {
		s.sigs = map[string]string{}
	}
	maps.Copy(s.sigs, c.sigs) // the process keeps functions that are gone
	if s.locals == nil {
		s.locals = map[string]diff.LocalType{}
	}
	maps.Copy(s.locals, c.locals) // and types
	s.structs.add(d)
	s.consts = s.consts.With(c.consts)
	if s.pointers == nil {
		s.pointers = diff.Pointers{}
	}
	s.pointers.Merge(c.pointers)
	if s.patched == nil {
		s.patched = map[string]bool{}
	}
	for _, f := range d.Changed {
		s.patched[f] = true
	}
	if s.behind == nil {
		s.behind = map[string]bool{}
	}
	for _, v := range d.Behind {
		s.behind[v] = true
	}
	if s.imported == nil {
		s.imported = map[string]bool{}
	}
	for _, imp := range s.imports {
		s.imported[imp] = true
	}
	if d.Gone != nil {
		s.gone, s.remains = d.Gone, d.Remains
	}
	return nil
}

// errNeedsRestart means the change cannot be hot-patched (a type, a global
// or a signature changed, or the agent refused it). Errors that wrap it are
// *restartError, which say why.
var errNeedsRestart = errors.New("change needs a restart")

// restartError is a change that needs a restart, with the reasons.
type restartError struct{ reasons []string }

func (e *restartError) Error() string {
	return errNeedsRestart.Error() + ": " + strings.Join(e.reasons, "; ")
}

func (e *restartError) Is(target error) bool { return target == errNeedsRestart }

// needsRestart returns a restartError for the reasons.
func needsRestart(reasons ...string) error { return &restartError{reasons} }

// reasons returns why err needs a restart.
func reasons(err error) []string {
	var re *restartError
	if errors.As(err, &re) {
		return re.reasons
	}
	return nil
}

// reason shortens a diff warning ("type changed (not supported):
// example.com/app/store.Pair") to "type changed: store.Pair". The
// restart says the rest.
func reason(w string) string {
	i := strings.LastIndex(w, ": ")
	if i < 0 {
		return w
	}
	what, sym := w[:i], w[i+2:]
	if j := strings.Index(what, " ("); j >= 0 {
		what = what[:j]
	}
	return what + ": " + shortName(sym)
}

// warnings returns d.Warnings as reasons for a restart.
func warnings(d *diff.Result) []string {
	var why []string
	for _, w := range d.Warnings {
		if strings.HasPrefix(w, "initialization changed") {
			// That is what computes the values.
			for _, v := range d.InInit {
				why = append(why, "initial value changed: "+shortName(v))
			}
		}
		why = append(why, reason(w))
	}
	return sortedOnce(why)
}

// check compares c with the running code and returns what to patch.
func (s *session) check(c *compiled) (*diff.Result, error) {
	if s.added && c.res.C != "" {
		return nil, needsRestart("the program doesn't have the C code of " + path.Base(c.res.ImportPath))
	}
	if s.added {
		c.init = nil // comes with the package itself, when that is loaded
		return &diff.Result{}, nil
	}
	var why []string
	if c.res.Asm != s.asm {
		why = append(why, "assembly changed: "+shortName(c.res.PkgPath))
	}
	if c.res.C != s.c {
		why = append(why, "C code changed: "+shortName(c.res.PkgPath))
	}
	for _, f := range diff.SignatureChanges(s.sigs, c.sigs) {
		if alias, ok := strings.CutPrefix(f, "type "); ok {
			why = append(why, "type changed: "+shortName(c.res.PkgPath+"."+alias))
		} else if c.replaced == nil {
			why = append(why, "signature changed: "+shortName(c.res.PkgPath+"."+f))
		}
	}
	for _, pkg := range s.blank {
		// What its init did (register a driver, ...) can't be undone.
		if !slices.Contains(c.res.Imports, pkg) && !s.builder.Imported(pkg) {
			why = append(why, "import removed: "+pkg)
		}
	}
	if types := diff.Renumbered(s.locals, c.locals); len(types) > 0 {
		for i, t := range types {
			types[i] = c.res.PkgPath + "." + t
		}
		why = append(why, "types declared inside functions got other numbers: "+names(types))
	}
	if name, value, owner := s.consts.Renumbered(c.consts); name != "" {
		in := c.res.PkgPath + "."
		why = append(why, fmt.Sprintf("constants renumbered: %s was %s, which is %s now", shortName(in+name), value, shortName(in+owner)))
	}
	d, err := diff.Objects(diff.Object{File: s.base, Captures: s.captures, Leaks: s.leaks, Gone: s.gone, Remains: s.remains},
		diff.Object{File: c.res.Object, Captures: c.res.Captures, Leaks: c.res.Leaks, Export: c.export, Replaced: c.replaced, Structs: c.relayout,
			Embeds: s.embedding(c), SetEmbeds: c.embeds != ""}, c.res.PkgPath)
	if err != nil {
		return nil, err
	}
	// What -ldflags -X gives a variable takes the place of its initial value.
	d.Values = slices.DeleteFunc(d.Values, func(v diff.Value) bool { return slices.Contains(s.builder.Flags.LinkVars, v.Name) })
	if c.same {
		d.Values = nil // the program has those of this source
	}
	refused := d.Refused
	if c.replaced != nil {
		for _, r := range c.replaced.Refused {
			if c.declares(r.Func) {
				refused = append(refused, r)
			}
		}
	}
	why = append(why, refusals(refused)...)
	if c.same {
		// It did the same at startup: only a variable is elsewhere. But an
		// embedded file may have been saved meanwhile.
		d.Warnings = slices.DeleteFunc(d.Warnings, func(w string) bool {
			return (strings.HasPrefix(w, "initialization changed") || strings.HasPrefix(w, "initial value changed")) && !slices.Contains(d.EmbedWarnings, w)
		})
		d.OnlyInit = false
	}
	if !d.OnlyInit || s.sources == nil || len(why) > 0 { // initsOf looks at the others
		for _, w := range warnings(d) {
			// The refusal says more.
			if !slices.ContainsFunc(why, func(s string) bool { return strings.HasPrefix(s, w+", ") }) {
				why = append(why, w)
			}
		}
	}
	if len(why) > 0 {
		return nil, needsRestart(why...)
	}
	return d, nil
}

// kept tells about closures that a patch could not reach.
func kept(funcs []string) {
	if len(funcs) > 0 {
		detail("closures already created by " + names(funcs) + " keep their old code: what they capture changed")
	}
}

// edit is what a save changes in a package: its new code, compared in d with
// the running code.
type edit struct {
	c *compiled
	d *diff.Result
}

// quiet reports whether the program does not need to know: nothing it runs
// changes.
func (e edit) quiet() bool { return !e.code() && len(e.d.Embeds) == 0 }

// code reports whether more changes than embedded files.
func (e edit) code() bool { return !e.d.NoCode() || len(e.c.init)+len(e.c.inits) > 0 }

// has reports whether the package has the descriptor of one of the types.
func (e edit) has(types map[string]proto.Lookups) bool {
	for typ := range types {
		if _, ok := e.d.Methods[typ]; ok {
			return true
		}
	}
	return false
}

// lookedUp names what a save changes that only changes methods that are looked
// up by name: the new ones, or else the types.
func lookedUp(edits []edit, methods map[string]proto.Lookups) (names []string) {
	for typ, l := range methods {
		for _, name := range l.New {
			if f := diff.MethodSymbol(typ, name); slices.ContainsFunc(edits, func(e edit) bool { return slices.Contains(e.d.Added, f) }) {
				names = append(names, f)
			}
		}
	}
	if len(names) == 0 {
		for typ := range methods {
			names = append(names, strings.TrimPrefix(typ, "*"))
		}
	}
	return sortedOnce(names)
}

// apply patches the edits into the process, all at once or, if it returns an
// error, not at all. Then it records them as running. affected, left and layouts
// are as in proto.Request, and so is methods. It returns the functions patched, and for a package without
// any, the packages whose init ran, as names does; the variables set; and where
// main was (proto.Response.Main).
func apply(edits []edit, affected []string, left map[string]string, layouts *proto.Layouts, methods map[string]proto.Lookups) (patched, vars []string, at []proto.Frame, err error) {
	t0 := time.Now()
	resp := &proto.Response{}
	quiet := len(methods) == 0 && !slices.ContainsFunc(edits, func(e edit) bool { return !e.quiet() })
	if !quiet {
		req := proto.Request{Affected: affected, Left: left, Layouts: layouts, Methods: methods, Main: true}
		if err := embedRequest(&req, edits, embedData(edits)); err != nil {
			return nil, nil, nil, err
		}
		for _, e := range edits {
			if len(e.d.Added) > 0 {
				details("new: %s", names(e.d.Added))
			}
			res := e.c.res
			switch {
			case e.c.s.added:
				// The others may use its code, which is all new.
				req.Archives = append(req.Archives, proto.Archive{Path: res.Object, PkgPath: res.PkgPath})
			case e.code() || len(e.d.Added) > 0 || e.has(methods):
				object := res.Object
				if len(e.c.inits) > 0 {
					object = e.c.initObject
				}
				req.Packages = append(req.Packages, proto.Package{Object: object, PkgPath: res.PkgPath, Funcs: slices.Concat(e.d.Changed, e.d.Wrappers), Closures: e.d.Closures, Values: valuesOf(e.d), Inits: e.c.inits, Init: e.c.init})
				req.Patched = append(req.Patched, e.c.names(e.d)...)
				req.PatchedVars = append(req.PatchedVars, e.vars()...)
			}
		}
		// Those packages may have been initialized by an earlier patch.
		if len(req.PatchedVars) == 0 && !slices.ContainsFunc(req.Patched, func(f string) bool { return !strings.HasSuffix(f, ".init") }) {
			looked := lookedUp(edits, methods)
			req.Patched, patched = slices.Concat(req.Patched, looked), looked
		}
		replace(edits, &req)
		leave(&req, edits[0].c.replaced)
		req.Patched, req.PatchedVars = fullNames(sortedOnce(req.Patched)), fullNames(sortedOnce(req.PatchedVars))
		// The agent looks for them in all of the packages.
		req.Linked = edits[0].c.s.builder.Flags.LinkVars
		if len(req.Packages) == 1 { // the form that older agents know (hgo patch)
			p := req.Packages[0]
			req.Object, req.PkgPath, req.Funcs, req.Closures, req.Values, req.Inits, req.Init = p.Object, p.PkgPath, p.Funcs, p.Closures, p.Values, p.Inits, p.Init
			req.Packages = nil
		}
		if resp, err = edits[0].c.s.send(req, edits); err != nil {
			return nil, nil, nil, err
		}
	}
	for _, e := range edits {
		if err := e.c.s.accept(e.c, e.d); err != nil {
			return nil, nil, nil, err
		}
		// Another patch may have initialized some of them before.
		e.c.init = slices.DeleteFunc(e.c.init, func(pkg string) bool { return !slices.Contains(resp.Inited, pkg) })
		patched, vars = append(patched, e.c.names(e.d)...), append(vars, e.vars()...)
	}
	if quiet {
		return nil, nil, nil, nil
	}
	if resp.Outdated != "" {
		return nil, nil, nil, needsRestart(resp.Outdated)
	}
	took := fmt.Sprintf("apply %s, total %s, code pool %d KiB", ms(time.Duration(resp.Micros)*time.Microsecond), ms(time.Since(t0)), resp.PoolUsed>>10)
	for _, e := range edits {
		line := path.Base(e.c.res.PkgPath) + ": compile " + ms(e.c.res.Compile)
		if e.c.res.Listed > 0 {
			line += " (after go list " + ms(e.c.res.Listed) + ")"
		}
		if len(edits) == 1 {
			line += ", " + took
		}
		details("%s", line)
	}
	if len(edits) > 1 {
		details("%d packages: %s", len(edits), took)
	}
	return sortedOnce(patched), sortedOnce(vars), resp.Main, nil
}

// names returns the functions that d patches. If there are none, and no
// variables, but types got other fields, or the new code imports packages for
// their init, that is what counts.
func (c *compiled) names(d *diff.Result) []string {
	if len(d.Changed) > 0 || len(d.Values) > 0 || len(c.inits) > 0 {
		return d.Changed
	}
	if len(d.Wrappers) > 0 {
		// Those of unnamed types ("go:struct { main.S }.F") say little.
		named := slices.DeleteFunc(slices.Clone(d.Wrappers), func(name string) bool { return strings.HasPrefix(name, "go:") })
		if len(named) > 0 {
			return named
		}
		return d.Wrappers
	}
	if types := d.Declared(); len(types) > 0 {
		return types
	}
	var names []string
	for _, pkg := range c.init {
		names = append(names, pkg+".init")
	}
	return names
}

// send sends req to the agent. When the patch uses code the program never
// linked, the agent names the missing symbols; send then adds the archives
// of their packages (from the importcfg files of the patched packages) and
// tries again, since those packages can need more packages in turn.
func (s *session) send(req proto.Request, edits []edit) (*proto.Response, error) {
	var files map[string]string
	added := map[string]bool{}
	req.Instance, req.Debug = *s.instance, s.debugInfo.works()
	for round := 0; ; round++ {
		resp, err := send(s.pid, req, s.interrupts)
		if err != nil {
			return nil, err
		}
		if os.Getenv("HOTGRAFT_VERBOSE") != "" {
			for _, st := range resp.Steps {
				detail("agent " + st)
			}
		}
		s.debugInfo.patched(req, resp)
		switch {
		case len(resp.Breakpoints) > 0:
			return nil, &breakpointError{resp.Breakpoints}
		case resp.OK:
			for _, p := range req.All() {
				resp.Values -= len(p.Values)
			}
			if resp.Values < 0 {
				return nil, needsRestart("the program was built with an older version of hotgraft, which can't set variables")
			}
			*s.instance = resp.Instance
			if len(req.Archives) > 0 {
				var pkgs []string
				for _, a := range req.Archives {
					pkgs = append(pkgs, a.PkgPath)
				}
				details("loaded code from %s", strings.Join(pkgs, ", "))
			}
			return resp, nil
		case resp.Running != "":
			return nil, needsRestart(stillRunning(req, resp))
		case resp.NeedsRestart:
			return nil, needsRestart(resp.Error)
		case len(resp.Unresolved) == 0 || round == 10:
			return nil, &agentError{resp.Error}
		}
		if files == nil {
			files = map[string]string{}
			for _, e := range edits {
				of, err := build.PackageFiles(e.c.res.ImportCfg)
				if err != nil {
					return nil, err
				}
				maps.Copy(files, of)
			}
			// They may have been compiled again after an importer, if that
			// makes no difference to it.
			for _, e := range edits {
				files[e.c.res.ImportPath] = e.c.res.Object
			}
		}
		more := 0
		add := func(pkg string) {
			if file, ok := files[pkg]; ok && !added[pkg] {
				added[pkg] = true
				req.Archives = append(req.Archives, proto.Archive{Path: file, PkgPath: pkg})
				more++
			}
		}
		for _, sym := range resp.Unresolved {
			add(build.SymbolPackage(sym))
		}
		if more == 0 {
			for _, pkg := range build.LinknamePackages(files, resp.Unresolved) {
				add(pkg)
			}
		}
		if more == 0 {
			return nil, needsRestart("needs code the running program does not have: " + names(resp.Unresolved))
		}
	}
}

// agentError is a patch the agent could not apply; the program is unchanged.
type agentError struct{ msg string }

func (e *agentError) Error() string { return "agent: " + e.msg }

// breakpointError is a patch that was refused because a debugger has
// breakpoints in these functions where the jump goes. Clearing one later would
// put the old code back into the middle of the jump.
type breakpointError struct{ funcs []string }

func (e *breakpointError) Error() string {
	return "not patched: a debugger has a breakpoint at the start of " + names(e.funcs)
}

// A patch takes milliseconds; a stuck program should not hang hgo. One that a
// debugger holds is not stuck: it may stand at a breakpoint for as long as
// someone looks at it.
var (
	agentTimeout = time.Minute
	agentCheck   = time.Second // how often to look for a debugger meanwhile
	agentRetry   = 100 * time.Millisecond
)

// send sends req to the agent of process pid and waits for its answer. A
// signal in interrupts ends the wait.
func send(pid int, req proto.Request, interrupts <-chan os.Signal) (*proto.Response, error) {
	return ask(pid, req, agentTimeout, interrupts, waitForDebugger)
}

// waitForDebugger says that hgo goes on when the program does.
func waitForDebugger() {
	step("waiting for the debugger to continue the program")
	emit("waiting_for_debugger", noDetails{})
}

// ask is send with a limit for the time without a debugger. held, unless it is
// nil, is called once if a debugger holds the program. Without a limit (0) it
// waits for as long as the program runs.
func ask(pid int, req proto.Request, limit time.Duration, interrupts <-chan os.Signal, held func()) (*proto.Response, error) {
	// Only talk to an agent in a folder no one else can write to.
	if _, err := proto.SocketDir(); err != nil {
		return nil, err
	}
	c, answer, err := request(pid, req)
	if err != nil {
		return nil, err
	}
	defer func() { c.Close() }()
	begin := time.Now()
	deadline := begin.Add(limit)
	var dropped error          // why the last connection ended without an answer
	var again <-chan time.Time // when to ask once more
	for {
		select {
		case a := <-answer:
			if !a.dropped || time.Since(begin) > agentTimeout {
				return a.resp, a.err
			}
			dropped, again = a.err, time.After(agentRetry)
		case <-again:
			again = nil
			next, ch, err := request(pid, req)
			if err != nil { // the program ended
				return nil, dropped
			}
			c.Close()
			c, answer = next, ch
		case sig := <-interrupts:
			return nil, interrupted{sig}
		case <-time.After(agentCheck):
		}
		switch {
		case debugged(pid):
			deadline = time.Now().Add(limit)
			if held != nil {
				held()
				held = nil
			}
		case limit > 0 && time.Now().After(deadline):
			return nil, fmt.Errorf("the program's agent did not answer for %s", limit)
		}
	}
}

// A reply is what came back over one connection to an agent.
type reply struct {
	resp *proto.Response
	err  error
	// The connection was closed instead of an answer. The agent never does that
	// with a request that it has read. But macOS drops a connection that a
	// program without free file descriptors can't accept, where others leave it
	// in the queue.
	dropped bool
}

// request sends req to the agent of process pid. The answer comes later.
func request(pid int, req proto.Request) (net.Conn, <-chan reply, error) {
	c, err := net.DialTimeout("unix", proto.SocketPath(pid), 5*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to agent: %w", err)
	}
	ch := make(chan reply, 1)
	go func() {
		if err := json.NewEncoder(c).Encode(req); err != nil {
			var lost *net.OpError
			ch <- reply{err: err, dropped: errors.As(err, &lost)}
			return
		}
		var resp proto.Response
		if err := json.NewDecoder(c).Decode(&resp); err != nil {
			var lost *net.OpError
			ch <- reply{err: fmt.Errorf("read agent response: %w", err), dropped: err == io.EOF || errors.As(err, &lost)}
			return
		}
		ch <- reply{resp: &resp}
	}()
	return c, ch, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

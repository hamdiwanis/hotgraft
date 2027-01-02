// Package agent runs inside the program being developed. hgo run adds it to
// the program's dev build; a program can also import it for its side effect:
//
//	import _ "github.com/hamdiwanis/hotgraft/agent"
//
// and be built with
//
//	-gcflags=all=-l -ldflags=-checklinkname=0
//
// It listens on a Unix socket (see proto.SocketPath) for patch requests from
// hgo. Set HOTGRAFT=off to disable it.
package agent

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/onpatch"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

var (
	mu       sync.Mutex
	hostSyms map[string]uintptr // host symbol table, read once
	modules  []*goloader.CodeModule
	// shared are symbols earlier patches placed in their own modules that
	// later patches must use rather than load again: package-level
	// variables (their state carries on), type descriptors and itabs (a
	// second copy would be a different type to the runtime).
	shared = map[string]uintptr{}
	// loadedFuncs are the entries of every function earlier patches loaded,
	// by name. A patch of a function redirects these copies too, so code
	// that still calls one (an older patch, a method table) runs the new
	// body, and a function a patch added can be patched again.
	//
	// The names are those of the newest code. A closure is named by its
	// position, so a patch can rename it: Request.Closures tells, and copies
	// move to the new name.
	loadedFuncs = map[string][]uintptr{}
	// moved are functions of the binary that have another name in the newest
	// code: their entries are in loadedFuncs, under that name, unless no
	// function there may take over from them. Those whose signature changed are
	// here too (signatures.go).
	moved = map[string]bool{}
	// dropped are the entries of closures of the program that keep their old
	// code, with their last names.
	dropped = map[uintptr]string{}
	// initedPkgs are packages whose init ran in a loaded module.
	initedPkgs = map[string]bool{}
	// instance is this program's proto.Response.Instance.
	instance = strconv.FormatInt(time.Now().UnixNano(), 36)

	// memProfile is there for the linker, which turns the memory profile off in
	// a program without that function. A patch may be the first to use it, with
	// net/http/pprof for example.
	memProfile func([]runtime.MemProfileRecord, bool) (int, bool)
)

func init() {
	forTests()
	forLayouts()
	if os.Getenv("HOTGRAFT") == "off" {
		return
	}
	if _, err := proto.SocketDir(); err != nil {
		fmt.Fprintln(os.Stderr, "hotgraft: agent disabled:", err)
		return
	}
	memProfile = runtime.MemProfile
	crashOutput()
	_ = os.Remove(proto.FailurePath(os.Getpid())) // left by a killed process that had the same id
	ln, err := proto.Listen(proto.SocketPath(os.Getpid()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hotgraft: agent disabled:", err)
		_ = os.WriteFile(proto.FailurePath(os.Getpid()), []byte(err.Error()), 0o600)
		return
	}
	start(ln)
	atMain()
}

// answer answers a request of hgo.
func answer(req proto.Request) proto.Response {
	if req.Test != "" {
		return test(req)
	}
	return Apply(req)
}

// readHostSyms sets hostSyms, the first time.
func readHostSyms() error {
	if hostSyms != nil {
		return nil
	}
	syms := make(map[string]uintptr)
	if err := goloader.RegSymbol(syms); err != nil {
		return fmt.Errorf("read host symbols: %w", err)
	}
	hostSyms = syms
	trampoline.HostCode = goloader.HostCode
	return nil
}

// Apply loads the requested functions and redirects the host's copies to
// them, and gives variables their new initial values and embedded files, all at
// once: until then the program runs the old code alone, and if anything fails
// before that, it goes on with it. The code of all packages is one module, so
// they can use what is new in each other, whichever way, and what several of
// them bring (an instance of a generic function, a type) is there once.
//
// Loaded code is never unloaded: a goroutine may still be running it, or a
// closure, method value or string may still point into it, and nothing short of
// scanning the whole heap could prove otherwise. Each patch takes one pool page
// (16 KiB) or a few, so the 48 MiB pool holds about 3,000 patches; when it is
// full the agent asks for a restart, which hgo run does on its own.
func Apply(req proto.Request) (resp proto.Response) {
	t0 := time.Now()
	// What the packages of the patch ask for, together.
	var funcs, init []string
	var asked []proto.Value
	var computed []proto.Init
	var literals []string // the symbol prefixes of the packages in asked
	closures := map[string]string{}
	news := fresh{funcs: map[string]bool{}, pkgs: map[string]string{}, archives: map[string]bool{}}
	pkgs := req.All()
	for _, p := range pkgs {
		news.pkgs[goloader.PathToPrefix(p.PkgPath)] = p.PkgPath
		for _, f := range p.Funcs {
			// Each package that uses an instance of a generic function has it.
			if !news.funcs[f] {
				news.funcs[f] = true
				funcs = append(funcs, f)
			}
		}
		for old, name := range p.Closures {
			if _, again := closures[old]; !again {
				closures[old] = name
			}
		}
		init, computed = append(init, p.Init...), append(computed, p.Inits...)
		if len(p.Values) > 0 {
			asked, literals = append(asked, p.Values...), append(literals, goloader.PathToPrefix(p.PkgPath))
		}
	}
	defer func() {
		resp.Micros, resp.Instance = time.Since(t0).Microseconds(), instance
		if resp.OK {
			resp.Values = len(asked)
			if len(req.Embeds) > 0 {
				if resp.Outdated = embedsChanged(req.EmbedFiles); resp.Outdated != "" {
					return // it restarts
				}
			}
			patched(onpatch.Patch{Funcs: slices.DeleteFunc(req.Patched, func(f string) bool {
				// hgo can't tell whether an earlier patch had the package.
				pkg, ok := strings.CutSuffix(f, ".init")
				return ok && slices.Contains(init, pkg) && !slices.Contains(resp.Inited, pkg)
			}), Vars: req.PatchedVars})
		}
	}()
	mu.Lock()
	defer mu.Unlock()
	if req.Instance != "" && req.Instance != instance {
		return proto.Response{Error: "the program replaced itself (exec) and runs without the earlier patches", NeedsRestart: true}
	}
	// The loader works on the runtime's own tables; if it panics, report
	// it instead of taking the program down, and ask for a restart since
	// the process may hold a half-registered module.
	defer func() {
		if r := recover(); r != nil {
			resp = proto.Response{Error: fmt.Sprintf("loader panic: %v", r), NeedsRestart: true, Steps: resp.Steps}
		}
	}()

	fail := func(err error) proto.Response {
		return proto.Response{Error: err.Error(), Steps: resp.Steps}
	}
	step := func(format string, args ...any) {
		resp.Steps = append(resp.Steps, fmt.Sprintf("%6dµs ", time.Since(t0).Microseconds())+fmt.Sprintf(format, args...))
	}

	if req.View != nil {
		return show(req.View)
	}
	if req.CanEmbed {
		return proto.Response{OK: true, CanEmbed: canEmbed(), OnEmbed: len(onpatch.Embeds()) > 0}
	}
	if hostSyms == nil {
		if err := readHostSyms(); err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
		step("read %d host symbols", len(hostSyms))
	}

	if len(req.Find) > 0 {
		resp.Found = map[string][]string{}
		for _, name := range req.Find {
			if strings.HasPrefix(name, "type:") {
				// The program's types are not among its symbols.
				if typ := cmp.Or(goloader.HostType(name), shared[name]); typ != 0 {
					resp.Found[name] = goloader.MethodNames(typ)
				}
			} else if cmp.Or(hostSyms[name], shared[name]) != 0 || len(loadedFuncs[name]) > 0 {
				resp.Found[name] = nil
			}
		}
		resp.OK = true
		return resp
	}

	if len(req.Still) > 0 {
		resp.Still, resp.OK = still(req.Still), true
		return resp
	}

	// Recorded only once the patch is in: one that fails leaves the old code
	// running, under the old names.
	callers, out := copiesOf(maps.Keys(req.Leave)), copiesOf(maps.Keys(req.Left))
	stays := func(f string) proto.Response {
		resp = fail(fmt.Errorf("%s is still running, and calls the version of %s from before the patch", f, req.Leave[f]))
		resp.NeedsRestart, resp.Running = true, f
		return resp
	}
	gone := maps.Clone(dropped)
	for old, name := range closures {
		if name == "" {
			maps.Copy(gone, copiesOf(slices.Values([]string{old})))
		}
	}
	loaded, away := renumber(closures)
	var next *lookups // newest as it is with the patch, if that changes it
	live := func() proto.Response {
		loadedFuncs, moved, dropped = loaded, away, gone
		if next != nil {
			newest.Store(next)
			step("methods looked up by name: %d type(s) changed", len(req.Methods))
		}
		if f := left(callers); f != "" {
			return stays(f)
		}
		if len(callers) > 0 {
			step("no goroutine is left in %d function(s) that called one with another signature", len(callers))
		}
		resp.OK = true
		return resp
	}
	// Where a function runs now: its entry in the binary, if it has one, and
	// every copy an earlier patch loaded.
	targets := map[string][]uintptr{}
	for _, f := range funcs {
		if addr, ok := hostSyms[f]; ok && !away[f] {
			targets[f] = append(targets[f], addr)
		}
		targets[f] = append(targets[f], loaded[f]...)
	}
	// Before loading anything, so that a refused patch costs nothing.
	for _, f := range funcs {
		if slices.ContainsFunc(targets[f], trampoline.Breakpoint) {
			resp.Breakpoints = append(resp.Breakpoints, f)
		}
	}
	if len(resp.Breakpoints) > 0 {
		slices.Sort(resp.Breakpoints)
		resp.Error = trampoline.ErrBreakpoint.Error()
		return resp
	}
	values, err := prepareValues(asked)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	embeds, err := prepareEmbeds(req.Embeds, req.EmbedData)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	// noCode ends a patch that has no code to load.
	noCode := func() proto.Response {
		if len(req.Methods) > 0 {
			if next, err = nextLookups(req.Methods, nil); err != nil {
				resp = fail(err)
				resp.NeedsRestart = true
				return resp
			}
		}
		if len(embeds) == 0 {
			return live()
		}
		vs, restore, err := placeEmbeds(embeds)
		if err == nil {
			_, err = trampoline.RedirectAll(nil, vs...)
			restore()
		}
		if err != nil {
			resp = fail(valueFailure(err, embeds))
			resp.NeedsRestart = true
			return resp
		}
		for _, e := range embeds {
			e.record()
			step("%s: has its new files", e.Name)
		}
		return live()
	}
	types, err := prepareLayouts(req.Layouts, gone)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	undo := goloader.HideTypes(types.hide)
	defer func() {
		if !resp.OK {
			undo()
			if types.called && !resp.NeedsRestart {
				// They won't be made again without a patch.
				resp.Error += ", and reload.BeforeTypeChange may have dropped values already"
				resp.NeedsRestart, resp.Breakpoints = true, nil
			}
		}
	}()
	made, names, err := checkInits(computed)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	for _, in := range computed {
		if err := unchanged(in); err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
	}
	again, againNames := againVars(computed)
	methods := lookupsOf(req.Methods)
	if len(req.Methods) > 0 {
		if err := hook(); errors.Is(err, trampoline.ErrBreakpoint) {
			resp = fail(err)
			resp.Breakpoints = []string{"reflect.Value.MethodByName"}
			return resp
		} else if err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
	}

	// Nothing calls the others: the linker left them out, or no patch used
	// them yet. Code that does brings them as they are then.
	if n := len(funcs); n > 0 {
		funcs = slices.DeleteFunc(funcs, func(f string) bool { return len(targets[f]) == 0 })
		if len(funcs) < n {
			step("%d functions are not in the program", n-len(funcs))
		}
	}
	if len(funcs) == 0 && len(init) == 0 && len(values) == 0 && len(computed) == 0 && len(types.list) == 0 && len(methods) == 0 {
		return noCode()
	}

	var extra [][2]string // the other objects to take code from
	for _, a := range req.Archives {
		if prefix := goloader.PathToPrefix(a.PkgPath); news.pkgs[prefix] == "" {
			news.archives[prefix] = true
			extra = append(extra, [2]string{a.Path, a.PkgPath})
		}
	}
	for _, p := range pkgs[1:] {
		extra = append(extra, [2]string{p.Object, p.PkgPath})
	}

	symPtr := maps.Clone(hostSyms)
	for name := range away {
		delete(symPtr, name)
	}
	maps.Copy(symPtr, shared)
	types.drop(symPtr)
	// Functions earlier patches added (the binary has no copy): a patch of
	// another package may call them. Any copy will do, since patching one
	// redirects them all.
	for name, addrs := range loaded {
		if _, ok := symPtr[name]; !ok {
			symPtr[name] = addrs[len(addrs)-1]
		}
	}
	ran := maps.Clone(initedPkgs)
	for name := range symPtr {
		if pkg := news.owner(name); pkg != "" && !ran[pkg] {
			ran[pkg] = true // it is in the program
		}
		if news.has(name) || slices.ContainsFunc(literals, func(prefix string) bool { return isInitClosure(name, prefix) }) {
			delete(symPtr, name)
		}
	}

	load := slices.Concat(funcs, types.load(), methods)
	for _, v := range values {
		load = append(load, goloader.ValueOf(v.name))
	}
	for _, in := range computed {
		load = append(load, in.Func)
	}
	for _, name := range againNames {
		load = append(load, goloader.ValueOf(name))
	}
	set := goloader.Made{Vars: slices.Clone(made), Again: againNames} // in Vars, those that are not missing anything
	for _, in := range computed {
		set.Vars, set.Funcs = append(set.Vars, in.Unset...), append(set.Funcs, in.Func)
	}
	linker, needInit, err := goloader.ReadObjFuncs(pkgs[0].Object, pkgs[0].PkgPath, load, symPtr, extra, ran, init, os.Getenv("HOTGRAFT_NO_INIT") == "", set)
	if maps := (*goloader.LeftOutMaps)(nil); errors.As(err, &maps) {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	if r := (*goloader.RestartError)(nil); errors.As(err, &r) {
		resp = fail(r)
		resp.NeedsRestart = true
		return resp
	}
	if err != nil {
		return fail(fmt.Errorf("read object: %w", err))
	}
	if missing := goloader.UnresolvedSymbols(linker, symPtr); len(missing) > 0 {
		resp = fail(fmt.Errorf("unresolved symbols: %v", missing))
		resp.Unresolved = missing
		return resp
	}
	if len(needInit) > 0 && os.Getenv("HOTGRAFT_NO_INIT") != "" {
		resp = fail(fmt.Errorf("uses packages whose initialization never ran in this process: %v", needInit))
		resp.NeedsRestart = true
		return resp
	}
	if len(embeds) > 0 && len(needInit)+len(computed) > 0 {
		// It runs before the variables get their new files, and would use the
		// old ones.
		resp = fail(fmt.Errorf("embedded files changed, and new code has to be initialized before: %s", strings.Join(slices.Concat(made, needInit), ", ")))
		resp.NeedsRestart = true
		return resp
	}
	if len(types.list) > 0 && len(needInit)+len(computed) > 0 {
		// It could make values with the new layout while the type has the old
		// one, or read the old tags.
		if uses := types.usedEarly(linker, needInit, computed, req.Affected); uses != "" {
			resp = fail(types.fail("and new code that has to be initialized before uses " + uses))
			resp.NeedsRestart = true
			return resp
		}
	}
	if len(req.Methods) > 0 && len(needInit)+len(computed) > 0 {
		// A template that it runs would not find the new methods yet.
		if typ, uses := lookedUpEarly(linker, needInit, computed, req.Affected, req.Methods); uses != "" {
			resp = fail(fmt.Errorf("method set changed: %s, and new code that has to be initialized before uses %s", typ, uses))
			resp.NeedsRestart = true
			return resp
		}
	}
	for _, name := range req.Linked {
		if _, ok := linker.SymMap[name]; ok && symPtr[name] == 0 {
			resp = fail(fmt.Errorf("new variable with a value from -ldflags -X: %s", strings.ReplaceAll(name, "%2e", ".")))
			resp.NeedsRestart = true
			return resp
		}
	}
	if len(needInit) > 0 && len(load) > 0 {
		uses := goloader.HostUses(linker, needInit, made)
		old := oldCode(uses, req.Affected, funcs, symPtr)
		for _, v := range made {
			if slices.Contains(uses, v) {
				old = append(old, v) // it is set later
			}
		}
		for _, v := range values {
			if slices.Contains(uses, v.name) {
				old = append(old, v.name)
			}
		}
		for _, v := range againNames {
			if slices.Contains(uses, v) {
				old = append(old, v)
			}
		}
		if len(old) > 0 {
			resp = fail(fmt.Errorf("a new package starts with code that this save changes: %s", strings.Join(old, ", ")))
			resp.NeedsRestart = true
			return resp
		}
	}
	step("read %d object(s) and %d archive(s)", len(pkgs), len(req.Archives))
	if len(load) == 0 && len(needInit) == 0 {
		return noCode()
	}
	if os.Getenv("HOTGRAFT_DEBUG") != "" {
		for name, sym := range linker.SymMap {
			if sym.Func != nil {
				step("debug func %s off=%d funcdata=%v", name, sym.Offset, sym.Func.FuncData)
			} else {
				step("debug sym %s kind=%d off=%d", name, sym.Kind, sym.Offset)
			}
		}
	}
	// Runs the init of the packages in needInit.
	mod, err := goloader.Load(linker, symPtr)
	if errors.Is(err, goloader.ErrCodePoolFull) {
		resp = fail(fmt.Errorf("load: %w; a restart starts with an empty pool", err))
		resp.NeedsRestart = true
		return resp
	}
	if r := (*goloader.RestartError)(nil); errors.As(err, &r) {
		resp = fail(r)
		resp.NeedsRestart = true
		return resp
	}
	if err != nil {
		return fail(fmt.Errorf("load: %w", err))
	}
	modules = append(modules, mod)
	var jumps []trampoline.Jump
	var left []string // functions with breakpoints in the old code
	if req.Debug {
		defer func() { resp.Loaded = whereabouts(mod, jumps, left, resp.OK) }()
	}
	for _, pkg := range needInit {
		initedPkgs[pkg] = true
		step("initialized %s (new to this process)", pkg)
	}
	resp.Inited = needInit
	used, size := goloader.CodePoolUsage()
	resp.PoolUsed, resp.PoolSize = int64(used), int64(size)
	step("loaded and registered (code pool %d KiB of %d MiB)", used>>10, size>>20)

	// What the patch leaves for later ones to use, recorded at once if its
	// packages were initialized: they may have handed out anything by now.
	// Otherwise nothing knows the new code before the redirect.
	record := func(symbols map[string]uintptr) {
		for name, addr := range symbols {
			if _, ok := shared[name]; !ok {
				shared[name] = addr
			}
		}
	}
	recordVars := func() {
		for name := range mod.Globals {
			if _, ok := shared[name]; !ok {
				given[name] = []*goloader.CodeModule{mod}
			}
		}
		record(mod.Globals)
	}
	if len(needInit) > 0 {
		recordVars()
		record(mod.Types)
	}
	for name, addr := range mod.Syms {
		trampoline.Remember(addr)
		if as, ok := names[name]; ok {
			if name = as; name == "" {
				continue
			}
		}
		loaded[name] = append(loaded[name], addr)
		if len(needInit) > 0 && news.owner(name) == "" && !news.has(name) {
			loadedFuncs[name] = append(loadedFuncs[name], addr)
		}
	}

	if len(computed) > 0 {
		if err := runInits(mod, computed); err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
		step("computed the initial values of %v", slices.Concat(made, againNames))
	}
	if b := began.Load(); b != nil {
		// What the patch has brought is as its initialization left it.
		start, end := mod.Data()
		b.memory.Add(goloader.Variables(modules), slices.DeleteFunc(goloader.ModulePointers(), func(p [3]uintptr) bool { return p[0] < start || p[0] >= end }))
	}

	for _, f := range funcs {
		to := mod.Syms[f]
		if to == 0 {
			resp = fail(fmt.Errorf("%s: missing from loaded module", f))
			resp.NeedsRestart = len(needInit)+len(computed) > 0
			return resp
		}
		for _, from := range targets[f] {
			jumps = append(jumps, trampoline.Jump{From: from, To: to})
		}
		if req.Debug && slices.ContainsFunc(targets[f], trampoline.HasBreakpoint) {
			left = append(left, f)
		}
	}
	var sets []trampoline.Value
	for _, v := range values {
		vs, err := v.place(mod)
		if err != nil {
			resp = fail(valueFailure(err, nil))
			resp.NeedsRestart = true
			return resp
		}
		sets = append(sets, vs...)
	}
	if len(again) > 0 && types.relaid {
		// hgo doesn't ask for that: the old and the new value may be of a type
		// that has another layout.
		resp = fail(types.fail("and " + again[0].Name + " gets a new computed value"))
		resp.NeedsRestart = true
		return resp
	}
	var old olds
	for _, a := range again {
		v, err := placeAgain(a, mod)
		if err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
		old.add(&v, a, mod)
		sets = append(sets, v)
	}
	if len(again) > 0 { // others that are new were computed before, and checked then
		for _, in := range computed {
			for _, a := range in.Uses {
				old.use(a, strings.Join(in.Vars, ", "), mod)
			}
		}
	}
	if err := old.prepare(); err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	files, restore, err := placeEmbeds(embeds)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	defer restore()
	sets = append(sets, files...)
	relaid, err := types.place(mod)
	if err != nil {
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	sets = append(sets, relaid...)
	// All of them or none, and in one moment. With values, it is one at which
	// the callers are left already (signatures.go).
	leave := maps.Clone(out)
	if len(sets) > 0 {
		maps.Copy(leave, callers)
	}
	if len(req.Methods) > 0 {
		if next, err = nextLookups(req.Methods, mod); err != nil {
			resp = fail(err)
			resp.NeedsRestart = true
			return resp
		}
		sets = append(sets, lookupsValue(&next))
	}
	var main []uintptr
	if req.Main {
		main = trampoline.MainStack(hostSyms["runtime.main"])
	}
	patches, err := types.redirect(func() ([]*trampoline.Patch, error) {
		return old.redirect(func() ([]*trampoline.Patch, error) {
			return trampoline.RedirectAllLeft(jumps, entries(leave), patience, sets...)
		})
	})
	le, oe := (*layoutError)(nil), (*oldError)(nil)
	if errors.As(err, &le) || errors.As(err, &oe) {
		maps.DeleteFunc(mod.Types, func(name string, _ uintptr) bool { return news.in(name) })
		record(mod.Types)
		resp = fail(err)
		resp.NeedsRestart = true
		return resp
	}
	in, ve := (*trampoline.StillInError)(nil), (*trampoline.ValueError)(nil)
	switch {
	case errors.As(err, &in) && out[in.Entry] == "":
		return stays(callers[in.Entry])
	case errors.As(err, &in):
		resp = fail(errors.New(req.Left[out[in.Entry]]))
		resp.NeedsRestart = true
		return resp
	case errors.As(err, &ve):
		resp = fail(valueFailure(err, embeds))
		resp.NeedsRestart = true
		return resp
	}
	if err != nil {
		resp = fail(err)
		// Some things can't be taken back: what the init of a new package or of
		// a new variable did, and methods that types of the program got. They
		// would go on with the code of this patch whatever comes later.
		resp.NeedsRestart = errors.Is(err, trampoline.ErrNotUndone) || len(needInit)+len(computed) > 0 || mod.Filled
		var je *trampoline.JumpError
		switch {
		case errors.Is(err, trampoline.ErrTooFar) && errors.As(err, &je):
			for f, from := range targets {
				if slices.Contains(from, je.From) {
					resp = fail(goloader.TooFar(f, int(mod.Syms[f]-je.From)))
					resp.NeedsRestart = true
				}
			}
		case !resp.NeedsRestart && errors.Is(err, trampoline.ErrBreakpoint) && errors.As(err, &je):
			// Set since the first look, or further into the function than a
			// jump goes that is near.
			for f, from := range targets {
				if slices.Contains(from, je.From) {
					resp.Breakpoints = []string{f}
				}
			}
		}
		// The runtime knows the module's types from now on, and reflect may
		// hand them out: there must not be another map[string]int. Those that
		// have to do with the patched packages can still change.
		maps.DeleteFunc(mod.Types, func(name string, _ uintptr) bool { return news.in(name) })
		record(mod.Types)
		return resp
	}
	recordVars()
	types.drop(shared)
	record(mod.Types)
	for _, l := range types.list {
		step("%s: new layout", l.name)
	}
	defer func() { resp.Main = frames(main) }()
	for _, f := range funcs {
		n := len(targets[f])
		step("%s: %s (first of %d)", f, patches[0].Info(), n)
		patches = patches[n:]
	}
	for _, v := range values {
		v.record(mod)
		tests.set(v.name)
		step("%s: set to its new initial value", v.name)
	}
	if b := began.Load(); b != nil {
		for _, v := range sets {
			b.memory.Set(v.Addr, v.New, v.Size)
		}
	}
	forget(again, mod)
	for _, v := range againNames {
		tests.set(v)
		step("%s: set to its new initial value, which was computed", v)
	}
	for _, e := range embeds {
		e.record()
		step("%s: has its new files", e.Name)
	}
	return live()
}

// oldCode returns which of the symbols, all of the running program's, are
// functions that can come to run what a patch of funcs changes: those in the
// packages affected (proto.Request.Affected). Values of a type are another way
// to get there, if the patch has methods of the type.
func oldCode(symbols, affected, funcs []string, addrs map[string]uintptr) []string {
	pkgs := fresh{pkgs: map[string]string{}}
	for _, p := range affected {
		pkgs.pkgs[goloader.PathToPrefix(p)] = p
	}
	receivers := map[string]bool{}
	for _, f := range funcs {
		if i := strings.LastIndexByte(f, '.'); i > 0 { // pkg.(*T).M, pkg.T.M
			receivers[strings.NewReplacer("(*", "", ")", "").Replace(f[:i])] = true
		}
	}
	var out []string
	for _, name := range symbols {
		typ, isType := strings.CutPrefix(name, "type:")
		if itab, ok := strings.CutPrefix(name, "go:itab."); ok {
			typ, _, _ = strings.Cut(itab, ",")
			isType = true
		}
		if isType {
			if typ = strings.TrimPrefix(typ, "*"); receivers[typ] {
				out = append(out, typ)
			}
			continue
		}
		if f := runtime.FuncForPC(addrs[name]); f != nil && f.Entry() == addrs[name] && pkgs.owner(name) != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// renumber returns loadedFuncs and moved as they are once the closures of the
// running code have the names in closures.
func renumber(closures map[string]string) (funcs map[string][]uintptr, away map[string]bool) {
	funcs, away = maps.Clone(loadedFuncs), maps.Clone(moved)
	for old := range closures {
		delete(funcs, old)
		away[old] = true
	}
	for old, name := range closures {
		if name == "" {
			continue
		}
		var copies []uintptr
		if addr, ok := hostSyms[old]; ok && !moved[old] {
			copies = append(copies, addr)
		}
		copies = append(copies, loadedFuncs[old]...)
		if len(copies) > 0 { // or nothing uses it, and it is not in the program
			funcs[name] = append(copies, funcs[name]...)
		}
	}
	return funcs, away
}

// fresh tells which symbols a patch has to take from its own objects even
// though the host (or an earlier patch) has a symbol of the same name.
type fresh struct {
	funcs    map[string]bool   // the patched functions
	pkgs     map[string]string // the import paths of the patched packages, by symbol prefix (goloader.PathToPrefix)
	archives map[string]bool   // the packages in the request's archives, by prefix
}

// has reports whether name is such a symbol: the patched functions themselves,
// their closures, wrappers and range-over-func bodies (F.func1, F.deferwrap1,
// F-range1, ...), and the compiler-generated symbols of all packages it can
// take code from (pkg..stmp_0, pkg..dict, ...). Those names are assigned per
// compilation, so an existing symbol of the same name can hold something else
// entirely. A package's init task is not one: it says that its init ran.
func (f fresh) has(name string) bool {
	if f.funcs[name] {
		return true
	}
	for i := 1; i < len(name); i++ {
		switch name[i] {
		case '.':
			if f.funcs[name[:i]] {
				return true
			}
			if strings.HasPrefix(name[i:], "..") && (f.pkgs[name[:i]] != "" || f.archives[name[:i]]) && name[i:] != "..inittask" {
				return true
			}
		case '-':
			if strings.HasPrefix(name[i:], "-range") && f.funcs[name[:i]] {
				return true
			}
		}
	}
	return false
}

// in reports whether the name of a type has that of a patched package in it.
func (f fresh) in(name string) bool {
	for prefix := range f.pkgs {
		if strings.Contains(name, prefix+".") {
			return true
		}
	}
	return false
}

// owner returns which of the patched packages has the symbol name, if one has.
func (f fresh) owner(name string) string {
	for i := 1; i < len(name); i++ {
		if name[i] == '.' {
			if pkg := f.pkgs[name[:i]]; pkg != "" {
				return pkg
			}
		}
	}
	return ""
}

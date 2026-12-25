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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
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
	// function there may take over from them.
	moved = map[string]bool{}
	// initedPkgs are packages whose init ran in a loaded module.
	initedPkgs = map[string]bool{}
	// instance is this program's proto.Response.Instance.
	instance = strconv.FormatInt(time.Now().UnixNano(), 36)
)

func init() {
	if os.Getenv("HOTGRAFT") == "off" {
		return
	}
	if _, err := proto.SocketDir(); err != nil {
		fmt.Fprintln(os.Stderr, "hotgraft: agent disabled:", err)
		return
	}
	path := proto.SocketPath(os.Getpid())
	// Left by a killed process that had the same id.
	_ = os.Remove(path)
	_ = os.Remove(proto.FailurePath(os.Getpid()))
	ln, err := net.Listen("unix", path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		if ln != nil {
			ln.Close()
		}
		fmt.Fprintln(os.Stderr, "hotgraft: agent disabled:", err)
		_ = os.WriteFile(proto.FailurePath(os.Getpid()), []byte(err.Error()), 0o600)
		return
	}
	go serve(ln)
}

func serve(ln net.Listener) {
	var wait time.Duration
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// The program may be out of file descriptors for now. hgo is in
			// the queue and can wait for one.
			wait = min(max(2*wait, 5*time.Millisecond), 250*time.Millisecond)
			time.Sleep(wait)
			continue
		}
		wait = 0
		go func() {
			defer c.Close()
			var req proto.Request
			if err := json.NewDecoder(c).Decode(&req); err != nil {
				return
			}
			_ = json.NewEncoder(c).Encode(Apply(req))
			// Close only once hgo has read the response and hung up. The
			// decoder can leave bytes unread (the newline after the
			// request), and on Windows closing a socket with unread data
			// resets the connection, which can discard the response
			// before hgo reads it.
			if uc, ok := c.(*net.UnixConn); ok {
				_ = uc.CloseWrite()
			}
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(io.Discard, c)
		}()
	}
}

// Apply loads the requested functions and redirects the host's copies to
// them. Loaded code is never unloaded: a goroutine may still be running it, or
// a closure, method value or string may still point into it, and nothing short
// of scanning the whole heap could prove otherwise. Each patch takes one pool
// page (16 KiB), so the 48 MiB pool holds about 3,000 patches; when it is full
// the agent asks for a restart, which hgo run does on its own.
func Apply(req proto.Request) (resp proto.Response) {
	t0 := time.Now()
	defer func() {
		resp.Micros, resp.Instance = time.Since(t0).Microseconds(), instance
		if resp.OK {
			patched(slices.DeleteFunc(req.Patched, func(f string) bool {
				// hgo can't tell whether an earlier patch had the package.
				pkg, ok := strings.CutSuffix(f, ".init")
				return ok && slices.Contains(req.Init, pkg) && !slices.Contains(resp.Inited, pkg)
			}))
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

	if hostSyms == nil {
		syms := make(map[string]uintptr)
		if err := goloader.RegSymbol(syms); err != nil {
			resp = fail(fmt.Errorf("read host symbols: %w", err))
			resp.NeedsRestart = true
			return resp
		}
		hostSyms = syms
		trampoline.HostCode = goloader.HostCode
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

	// Recorded only once the patch is in: one that fails leaves the old code
	// running, under the old names.
	funcs, away := renumber(req.Closures)
	// Where a function runs now: its entry in the binary, if it has one, and
	// every copy an earlier patch loaded.
	places := func(f string) []uintptr {
		if addr, ok := hostSyms[f]; ok && !away[f] {
			return append([]uintptr{addr}, funcs[f]...)
		}
		return funcs[f]
	}
	// Before loading anything, so that a refused patch costs nothing.
	for _, f := range req.Funcs {
		if slices.ContainsFunc(places(f), trampoline.Breakpoint) {
			resp.Breakpoints = append(resp.Breakpoints, f)
		}
	}
	if len(resp.Breakpoints) > 0 {
		resp.Error = trampoline.ErrBreakpoint.Error()
		return resp
	}
	if req.Check {
		resp.OK = true
		return resp
	}
	if len(req.Funcs) == 0 && len(req.Init) == 0 {
		loadedFuncs, moved = funcs, away
		resp.OK = true
		return resp
	}

	symPtr := maps.Clone(hostSyms)
	maps.Copy(symPtr, shared)
	// Functions earlier patches added (the binary has no copy): a patch of
	// another package may call them. Any copy will do, since patching one
	// redirects them all.
	for name, addrs := range funcs {
		if _, ok := symPtr[name]; !ok {
			symPtr[name] = addrs[len(addrs)-1]
		}
	}
	prefix := goloader.PathToPrefix(req.PkgPath)
	for name := range symPtr {
		if mustLoadFresh(name, prefix, req.Funcs) {
			delete(symPtr, name)
		}
	}

	targets := map[string][]uintptr{} // before the copies this patch loads
	n := 0
	for _, f := range req.Funcs {
		targets[f] = places(f)
		n += len(targets[f])
	}
	if n == 0 {
		// Nothing calls any of them: the linker left them out, or no patch
		// used them yet. One that does will load them as they are then.
		step("not in the program: %v", req.Funcs)
		if len(req.Init) == 0 {
			loadedFuncs, moved = funcs, away
			resp.OK = true
			return resp
		}
		req.Funcs = nil
	}

	var extra [][2]string
	for _, a := range req.Archives {
		extra = append(extra, [2]string{a.Path, a.PkgPath})
	}
	linker, needInit, err := goloader.ReadObjFuncs(req.Object, req.PkgPath, req.Funcs, symPtr, extra, initedPkgs, req.Init, os.Getenv("HOTGRAFT_NO_INIT") == "")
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
	step("read object and %d archive(s)", len(extra))
	if len(req.Funcs) == 0 && len(needInit) == 0 {
		loadedFuncs, moved = funcs, away
		resp.OK = true
		return resp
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
	for _, m := range []map[string]uintptr{mod.Globals, mod.Types} {
		for name, addr := range m {
			if _, ok := shared[name]; !ok {
				shared[name] = addr
			}
		}
	}
	for name, addr := range mod.Syms {
		trampoline.Remember(addr)
		funcs[name] = append(funcs[name], addr)
		// Code of other packages stays whatever happens to the patch: its
		// package may just have been initialized.
		if !strings.HasPrefix(name, prefix+".") && !mustLoadFresh(name, prefix, req.Funcs) {
			loadedFuncs[name] = append(loadedFuncs[name], addr)
		}
	}
	for _, pkg := range needInit {
		initedPkgs[pkg] = true
		step("initialized %s (new to this process)", pkg)
	}
	resp.Inited = needInit
	used, size := goloader.CodePoolUsage()
	resp.PoolUsed, resp.PoolSize = int64(used), int64(size)
	step("loaded and registered (code pool %d KiB of %d MiB)", used>>10, size>>20)

	var jumps []trampoline.Jump
	for _, f := range req.Funcs {
		to := mod.Syms[f]
		if to == 0 {
			return fail(fmt.Errorf("%s: missing from loaded module", f))
		}
		for _, from := range targets[f] {
			jumps = append(jumps, trampoline.Jump{From: from, To: to})
		}
	}
	// All of them or none.
	patches, err := trampoline.RedirectAll(jumps)
	if err != nil {
		resp = fail(err)
		var je *trampoline.JumpError
		switch {
		case errors.Is(err, trampoline.ErrNotUndone):
			resp.NeedsRestart = true
		case errors.Is(err, trampoline.ErrBreakpoint) && errors.As(err, &je):
			// Set since the first look, or further into the function than a
			// jump goes that is near.
			for f, from := range targets {
				if slices.Contains(from, je.From) {
					resp.Breakpoints = []string{f}
				}
			}
		}
		return resp
	}
	for _, f := range req.Funcs {
		if n := len(targets[f]); n > 0 {
			step("%s: %s (first of %d)", f, patches[0].Info(), n)
			patches = patches[n:]
		}
	}
	loadedFuncs, moved = funcs, away
	resp.OK = true
	return resp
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
		funcs[name] = append(copies, funcs[name]...)
	}
	return funcs, away
}

// mustLoadFresh reports whether a symbol has to come from the new object even
// though the host (or an earlier patch) has a symbol of the same name: the
// patched functions themselves, their closures, wrappers and range-over-func
// bodies (F.func1, F.deferwrap1, F-range1, ...), and the package's
// compiler-generated symbols (pkg..stmp_0, pkg..dict, ...). Those names are
// assigned per compilation, so an existing symbol of the same name can hold
// something else entirely. prefix is the package's symbol prefix
// (goloader.PathToPrefix).
func mustLoadFresh(name, prefix string, funcs []string) bool {
	if strings.HasPrefix(name, prefix+"..") {
		return true
	}
	for _, f := range funcs {
		if name == f || strings.HasPrefix(name, f+".") || strings.HasPrefix(name, f+"-range") {
			return true
		}
	}
	return false
}

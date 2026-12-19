// Package agent runs inside the program being developed. Import it for its
// side effect:
//
//	import _ "github.com/hamdiwanis/hotgraft/agent"
//
// and build the program with
//
//	-gcflags=all=-l -ldflags=-checklinkname=0
//
// It listens on a Unix socket (see proto.SocketPath) for patch requests from
// the hotgraft command. Set HOTGRAFT=off to disable it.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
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
	// loadedGlobals are package-level variables that live in loaded modules
	// rather than the program; initedPkgs are packages whose init ran in one.
	loadedGlobals = map[string]uintptr{}
	initedPkgs    = map[string]bool{}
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
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		if ln != nil {
			ln.Close()
		}
		fmt.Fprintln(os.Stderr, "hotgraft: agent disabled:", err)
		return
	}
	go serve(ln)
}

func serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			var req proto.Request
			if err := json.NewDecoder(c).Decode(&req); err != nil {
				return
			}
			_ = json.NewEncoder(c).Encode(Apply(req))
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
	defer func() { resp.Micros = time.Since(t0).Microseconds() }()
	mu.Lock()
	defer mu.Unlock()

	fail := func(err error) proto.Response {
		return proto.Response{Error: err.Error(), Steps: resp.Steps}
	}
	step := func(format string, args ...any) {
		resp.Steps = append(resp.Steps, fmt.Sprintf("%6dµs ", time.Since(t0).Microseconds())+fmt.Sprintf(format, args...))
	}

	if hostSyms == nil {
		hostSyms = make(map[string]uintptr)
		if err := goloader.RegSymbol(hostSyms); err != nil {
			hostSyms = nil
			return fail(fmt.Errorf("read host symbols: %w", err))
		}
		step("read %d host symbols", len(hostSyms))
	}

	symPtr := maps.Clone(hostSyms)
	// Globals that earlier patches brought in (new variables, packages the
	// program never linked) are shared, not reloaded: their state carries on.
	for name, addr := range loadedGlobals {
		symPtr[name] = addr
	}
	for _, f := range req.Funcs {
		if _, ok := hostSyms[f]; !ok {
			return fail(fmt.Errorf("%s: not in the running binary (new functions are not supported)", f))
		}
	}
	for name := range symPtr {
		if mustLoadFresh(name, req.PkgPath, req.Funcs) {
			delete(symPtr, name)
		}
	}

	var extra [][2]string
	for _, a := range req.Archives {
		extra = append(extra, [2]string{a.Path, a.PkgPath})
	}
	linker, needInit, err := goloader.ReadObjFuncs(req.Object, req.PkgPath, req.Funcs, symPtr, extra, initedPkgs, os.Getenv("HOTGRAFT_NO_INIT") == "")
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
	if err != nil {
		return fail(fmt.Errorf("load: %w", err))
	}
	modules = append(modules, mod)
	for name, addr := range mod.Globals {
		if _, ok := loadedGlobals[name]; !ok {
			loadedGlobals[name] = addr
		}
	}
	for _, pkg := range needInit {
		initedPkgs[pkg] = true
		step("initialized %s (new to this process)", pkg)
	}
	used, size := goloader.CodePoolUsage()
	resp.PoolUsed, resp.PoolSize = int64(used), int64(size)
	step("loaded and registered (code pool %d KiB of %d MiB)", used>>10, size>>20)

	for _, f := range req.Funcs {
		to := mod.Syms[f]
		if to == 0 {
			return fail(fmt.Errorf("%s: missing from loaded module", f))
		}
		p, err := trampoline.RedirectAddr(hostSyms[f], to)
		if err != nil {
			return fail(fmt.Errorf("%s: %w", f, err))
		}
		step("%s: %s", f, p.Info())
	}
	resp.OK = true
	return resp
}

// mustLoadFresh reports whether a symbol has to come from the new object even
// though the host has a symbol of the same name: the patched functions
// themselves, their closures and wrappers (F.func1, F.deferwrap1, ...), and
// the package's compiler-generated symbols (pkg..stmp_0, pkg..dict, ...).
// Those names are assigned per compilation, so the host's symbol of the same
// name can hold something else entirely.
func mustLoadFresh(name, pkgPath string, funcs []string) bool {
	if strings.HasPrefix(name, pkgPath+"..") {
		return true
	}
	for _, f := range funcs {
		if name == f || strings.HasPrefix(name, f+".") {
			return true
		}
	}
	return false
}

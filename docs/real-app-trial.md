# Real-app trial

`examples/server` is a small HTTP service written to look like ordinary code: handlers as methods on a struct, logging middleware built from a closure, a generic function and a generic type, an interface with its implementation in a subpackage (`store`), a background goroutine, two files in `main`. `TestServer` in `e2e/` runs it under `hgo run` and makes 22 typical edits. For each one it waits for hotgraft's verdict, checks the HTTP response shows the change, checks a visit counter kept its value (state survived), then reverts the edit.

```bash
GO=go1.25.14 go test -tags e2e -v -run TestServer ./e2e
HOTGRAFT_E2E_REPORT=results.md go test -tags e2e -run TestServer ./e2e   # also write the table
```

## Result

**22/22 as hoped** on macOS arm64 with Go 1.25, 1.26 and 1.27, and on Linux arm64 and emulated amd64 (see below). Before the fixes in this round it was 10/21.

| Edit | Outcome |
|---|---|
| method body, constant, second file, new helper called from a handler | patched, ~40-60 ms |
| closure in middleware (created once at startup) | patched, including the running closure |
| generic function, method of a generic type | patched |
| goroutine started from a handler, defer/recover added, anonymous struct type, new method on an existing type | patched |
| background goroutine's per-tick method | patched |
| function and interface method in a subpackage | patched |
| std function the program never called (`strings.Title`) | patched, code loaded from `strings` and `unicode` (~300 ms) |
| std package the program never imported (`crypto/sha1`) | patched, code loaded from its archive (~300 ms) |
| std package with init code the program never linked (`encoding/csv`) | restarts (state lost) |
| new struct field, new global variable | restarts (state lost) |
| compile error, signature change with callers not yet updated | compiler messages shown, program untouched |

## What the trial found, and the fixes

1. **Saves seen mid-write.** A save that truncates and then writes was seen twice: once patched, once "no change", and every later message belonged to the wrong edit. `run` now waits until the files stop changing (one poll interval) before compiling.
2. **Closures created before the patch kept the old code.** `logging(mux)` runs once at startup; its closure serves every request. Only `logging` itself was redirected. Changed closures are now redirected too, but only when their enclosing function creates the same closure contexts, in the same order, before and after the edit. Otherwise a closure object made by the old code would run new code that reads its captured variables at the wrong offsets.
3. **Function metadata mistaken for globals.** `F.argliveinfo`, `F.stkobj` and similar data change with a function's body; they were reported as "global changed size" and forced a restart (generic functions, any added `defer`).
4. **Generic instantiations were ignored.** Their code (`TopN[go.shape.string]`) is marked DUPOK and was skipped by the diff. Now included.
5. **New globals were patched silently.** Their initializer would never run, so `var x = compute()` would read zero. They now restart.
6. **Code the program never linked** (the expected top gap). When the agent reports unresolved symbols, the CLI adds the archives of their packages from the build's importcfg and retries; new packages can pull in more. Only reachable code is loaded, and everything the program already has still resolves to the program's copy. The importcfg archives are now built with the program's `-gcflags=all=-l`, so they are exactly what it was linked from. A package the program never contained that has initialization code is refused, and `run` restarts: its globals would otherwise be uninitialized. So is anything still unresolved.
7. **Edits in other packages were not noticed.** `run` now watches every package of the main module that the program uses (excluding hotgraft's own agent), keeps a baseline per package, and patches each changed package under its import path.
8. **`defer mu.Unlock()` in a non-main package failed to load.** Since Go 1.22 such a defer becomes a wrapper whose `wrapinfo` names the wrapped function as an offset into the module's own code, which cannot reach a function in the host. The runtime only reads wrapinfo for goroutine start PCs in execution traces, so an unreachable one now points at the module's first function.
9. **Compile errors** showed the `go tool compile` command line; they now show the compiler's messages with paths relative to the package.

## Still not supported

- Type changes, new or resized globals, new package initialization: restart (automatic under `run`).
- A changed closure whose captured variables changed: the enclosing function is patched, closures created earlier keep the old code until recreated.
- A goroutine already inside a loop keeps running the old loop body; it picks up changes in the functions it calls. Put long-running loop bodies in a function.
- Packages outside the main module (dependencies) are not watched.
- Memory: loaded code is never freed (about 40-55 KiB per patch, about 1,200 patches per run).

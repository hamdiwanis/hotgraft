# Testing

hotgraft is tested the way it's used: real programs, run under `hgo`, edited while they run, and checked from the outside.

## Running the tests

```sh
go test ./cmd/hgo ./internal/build ./internal/diff ./internal/proto    # unit tests
go test -gcflags=all=-l -ldflags=-checklinkname=0 ./internal/trampoline
go test -timeout 30m -tags e2e -v ./e2e                                # end to end
GO=go1.26.12 go test -timeout 30m -tags e2e -v ./e2e                   # with another toolchain
```

The end-to-end suite builds `hgo`, starts each program under it, applies edits to the source, waits for hgo's verdict, checks the result over HTTP or the program's output, and reverts.

The unit tests cover the diff's rules (restart warnings, closures created in `init`, dotted package paths, range-over-func bodies, signatures, package APIs), the compile step (symbol-to-package names such as `type:*strings.Builder`, export data, importcfg overrides, the `go.mod` stamp, import parsing) and `hgo`'s own helpers (exit codes, package order, messages). `TestRedirectLeafUnderLoad` in `internal/trampoline` redirects and restores a frameless leaf function 2,000 times while goroutines call it in a loop.

## The suite

| Test | What it checks |
|---|---|
| `TestSoak` | 20,000 redirects of a function while 8 goroutines call it and the GC runs in a loop (`GOGC=10`). |
| `TestGraft` | 40 consecutive patches of a hot function under the same load. Every variant must print correct values. |
| `TestServer` | 24 typical edits to `examples/server`: handlers, closures, generics, subpackages, new imports, new globals, type changes, compile errors. After each one a visit counter must have kept its value. |
| `TestNewGlobal` | A global added by a patch keeps its value through later patches. |
| `TestWorkspace` | A `go.work` workspace of two modules: edits in both patch, and neither `go.work` nor `go.mod` changes. |
| `TestBuildFlags` | `-tags` selects the right files and an `-ldflags -X` value survives patches. |
| `TestCgo` | A cgo package restarts and runs the new code. |
| `TestRace` | `-race` is refused with an explanation. |
| `TestPackages` | A program of several packages: a package path with a dot, a constant used by another package, a new function called from another package and then edited again, a save that breaks one package (nothing applies until it is fixed, then both edits do), and restarts for a field swap, an `init` change and a signature change. |
| `TestOldGoLine` | A `go 1.21` module keeps one loop variable per loop, before and after a patch. |
| `TestAssembly` | A function that calls an assembly function patches. |
| `TestEarlyExit` | A program that exits before its agent starts ends hgo with the program's exit code. |
| `TestStripped` | `-ldflags "-s -w"` still leaves a program hgo can patch. |
| `TestPoolFull` | A full code pool restarts the program, and patching continues. |
| `TestGoHTTPBin`, `TestGlance` | Edits to two open-source programs, cloned unmodified at pinned commits. |

Settings: `HOTGRAFT_FLIPS` (soak length), `HOTGRAFT_ROUNDS`, `HOTGRAFT_DURATION`, `HOTGRAFT_WORKERS` and `HOTGRAFT_GC=0` (graft test), `HOTGRAFT_E2E_REPORT` (write a Markdown table of results), `HOTGRAFT_E2E_TIMES` (log per-patch timings).

## Continuous integration

Every push and pull request, and a weekly run, runs the unit and end-to-end tests on:

| | Go 1.25 | Go 1.26 | Go 1.27 |
|---|---|---|---|
| Linux amd64 | ✅ | ✅ | ✅ |
| Linux arm64 | ✅ | ✅ | ✅ |
| macOS arm64 | ✅ | ✅ | ✅ |
| macOS amd64 | ✅ | ✅ | ✅ |
| Windows amd64 | ✅ | ✅ | ✅ |
| Windows arm64 | ✅ | ✅ | ✅ |

plus `gofmt`, `go vet` on the whole module, a build of `hgo` without cgo, a dev-mode build of the examples, and a check that the newest Go release still matches the shared object-format files.

## Third-party programs

Two open-source programs run under `hgo` exactly as published, with `git status` clean throughout:

**[go-httpbin](https://github.com/mccutchen/go-httpbin)**: a handler's string literal and expression, a helper, middleware built at startup, a generic function, a function in a subpackage, a constant used by 9 functions, a new std import, and a new import with `init` code all patch live in 45–300 ms. A struct field added restarts, and a compile error is refused while the program keeps running.

**[glance](https://github.com/glanceapp/glance)**: a widget's render method, an HTTP handler and a startup helper patch live in about 300 ms; its main package is about 10,000 lines and is compiled whole for each patch.

## Bugs the tests have caught

A few of the problems these tests found, to show what they guard against:

- **Cross-modifying code on x86.** Writing the jump with one atomic store was enough on arm64, but on real x86 hardware a core that had already fetched the old bytes could run a mix of old and new. Found by the soak on CI; fixed by stopping the world and serializing cores.
- **Far-call stubs and preemption.** When loaded code ended up far from the program, the loader routed calls through a register that Go's async preemption doesn't save, and a preempted goroutine jumped to garbage after ten minutes of patching. Fixed by the in-binary code pool, so calls are always direct.
- **Same-length string edits** (`"v1"` to `"v2"`) were invisible to the diff, because it fingerprinted a string header rather than the string. Fixed by fingerprinting local data by content.
- **Saves during a patch** were sometimes lost. Fixed by comparing against the snapshot a patch was built from.
- **Preempted leaf functions.** Stopping the world was thought to keep goroutines out of a function's first bytes, but the runtime can preempt a small leaf function between its first instructions, and a goroutine resumed inside the new jump. `TestRedirectLeafUnderLoad` crashed amd64 within a few cycles; fixed by checking goroutine stacks before writing.

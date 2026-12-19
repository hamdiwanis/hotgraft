# Testing

hotgraft is tested the way it's used: real programs, run under `hgo`, edited while they run, and checked from the outside.

## Running the tests

```sh
go test ./internal/build ./internal/diff ./internal/proto     # unit tests
go test -gcflags=all=-l -ldflags=-checklinkname=0 ./internal/trampoline
go test -tags e2e -v ./e2e                                     # end to end
GO=go1.26.12 go test -tags e2e -v ./e2e                        # with another toolchain
```

The end-to-end suite builds `hgo`, starts each program under it, applies edits to the source, waits for hgo's verdict, checks the result over HTTP or the program's output, and reverts.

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
| `TestPoolFull` | A full code pool restarts the program, and patching continues. |
| `TestGoHTTPBin`, `TestGlance` | Edits to two open-source programs, cloned unmodified at pinned commits. |

Settings: `HOTGRAFT_FLIPS` (soak length), `HOTGRAFT_ROUNDS`, `HOTGRAFT_DURATION`, `HOTGRAFT_WORKERS` (graft test), `HOTGRAFT_E2E_REPORT` (write a Markdown table of results), `HOTGRAFT_E2E_TIMES` (log per-patch timings).

## Continuous integration

Every push and pull request runs the whole suite on:

| | Go 1.25 | Go 1.26 | Go 1.27 |
|---|---|---|---|
| Linux amd64 | :material-check: | :material-check: | :material-check: |
| Linux arm64 | :material-check: | :material-check: | :material-check: |
| macOS arm64 | :material-check: | :material-check: | :material-check: |
| macOS amd64 | :material-check: | :material-check: | :material-check: |
| Windows amd64 | :material-check: | :material-check: | :material-check: |
| Windows arm64 | :material-check: | :material-check: | :material-check: |

plus `gofmt`, `go vet`, and a check that the newest Go release still matches the shared object-format files.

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

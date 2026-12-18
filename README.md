<p align="center"><img src="docs/assets/logo.svg" alt="hotgraft" width="480"></p>

<p align="center">
  <b>Hot reload for Go.</b> Save a file and your running program picks up the new code in about 50 ms,<br>
  with every goroutine, connection and in-memory value still in place.
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
  <img src="https://img.shields.io/badge/go-1.25%20%7C%201.26%20%7C%201.27-00ADD8" alt="Go 1.25, 1.26, 1.27">
  <img src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20(amd64%2C%20arm64)-lightgrey" alt="Platforms">
  <img src="https://img.shields.io/badge/status-alpha-orange" alt="Status: alpha">
</p>

---

```console
$ hgo run ./cmd/server
hgo: building /src/myapp/cmd/server
hgo: watching /src/myapp/cmd/server, 5 package(s) (pid 41210)
                                                    # edit a handler, save
patched main.(*Server).hello: compile 36ms, cached, diff 1ms, apply 5ms, total 44ms, code pool 16 KiB
hgo: 1 function(s) live in 44ms
```

Tools like `air` or `watchexec` rebuild and restart your program on every save. That's simple and safe, but each restart throws away whatever the program had built up: caches, sessions, websocket connections, a game's world, the state you clicked through to reach a bug. **hotgraft patches the running process instead.** It compiles only the package you changed, loads the new function bodies into the program, and redirects the old ones to them.

## Quick start

Requires Go 1.25, 1.26 or 1.27, on macOS or Linux (amd64 or arm64).

```sh
go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest
cd your/module
hgo run ./cmd/yourapp [args...]
```

Then edit and save. Your program needs no changes: hgo adds its agent to the dev build through `go build -overlay` and a temporary copy of your `go.mod`. Your files and `go.mod` are never touched.

To see it on something visual, try the coloured Game of Life in this repo:

```sh
git clone https://github.com/hamdiwanis/hotgraft && cd hotgraft
hgo run ./examples/life
```

Change `Rule` in `examples/life/main.go` (try `return n == 3 || n == 6`), or `Glyph` or `Title`, and save. The new rule takes over mid-game, and the board keeps evolving.

## What patches live, what restarts

| Change | Result |
|---|---|
| Function and method bodies, closures, anonymous structs, `defer`/`recover` | live |
| Generic functions and methods of generic types | live |
| Constants (every function using them is re-patched) | live |
| New functions and methods, new calls into std or module packages | live |
| New global variables with a constant or zero initial value (they keep their value across later patches) | live |
| Imports of packages the program never linked, including ones with `init` code (it runs once, as at startup) | live |
| Code running in background goroutines, and middleware closures built at startup | live (next call) |
| New or changed struct fields, new globals whose initial value is computed (`var x = f()`) | **automatic restart** |
| Compile errors | shown; the program keeps running the last good code |

hgo restarts by itself when it must, so `hgo run` is never worse than a restart-on-save tool. Each restart is reported in one line. The details: [docs/real-app-trial.md](docs/real-app-trial.md) (22 typical edits) and [docs/third-party-trial.md](docs/third-party-trial.md) (go-httpbin and glance, unmodified).

## How it works

1. **Dev build.** `hgo run` builds with inlining off (`-gcflags=all=-l`), so every call goes through the function it names. A small agent in the program listens on a local socket.
2. **Compile on save.** hgo watches your module's packages. On a save it recompiles the changed package with `go tool compile` against the program's own export data, and compares the object code with the last version, function by function.
3. **Load.** The agent links the changed functions into the running process with a modified copy of [goloader](https://github.com/pkujhd/goloader). The new code resolves its calls to the program's own functions and globals, so it shares their state. The new code is also registered with the runtime, so stack traces, the GC and `panic`/`recover` work in patched code.
4. **Redirect.** The first instruction of each old function becomes a jump to the new one: one `B` on arm64, one `JMP` on amd64. On amd64 the jump is written with the world stopped, so no goroutine is paused inside the bytes being replaced. On Apple silicon the page is swapped atomically, since a page there is never writable and executable at once. Goroutines in the middle of the old code are never hurt.

More: [docs/spike-results.md](docs/spike-results.md) has the design, the numbers and the bugs found along the way.

## Commands

```
hgo run [flags] PKG [ARGS...]               build, run and hot-patch PKG
    -go GO            toolchain to build and patch with (default go)
    -tags T           build tags, as for go build
    -ldflags F        extra linker flags, e.g. -X main.version=dev
    -poll D           how often to look for saves (default 20ms)
hgo patch -pid PID [-funcs pkg.F,...] PKG   patch an already running program once
hgo version                                 print the version
```

The program must be built and patched with the same toolchain. `hgo patch` needs the program to import `github.com/hamdiwanis/hotgraft/agent` itself.

**Workspaces** (`go.work`) work too: hgo uses a temporary copy of the workspace file with its agent added, and patches code in every module of the workspace. **cgo:** packages with cgo files can't be compiled on their own, so a change to one restarts the program; the rest of the program still patches live. **`-race`** is refused, because patches would not be race-instrumented.

## Limitations

- **Development only.** Dev builds turn off inlining, and loaded code is never freed: a patch takes one 16 KiB page, so a process takes about 3,000 patches before hgo restarts it. Don't use it on production processes.
- **Go 1.25–1.27.** Each Go release changes the object format a little. A new release needs a small generated table (see [internal/goloader/toolchain](internal/goloader/toolchain/README.md)).
- **Platforms.** macOS and Linux, on amd64 and arm64. Not Windows yet: see [docs/platforms.md](docs/platforms.md).
- **Not live yet:** type layout changes and new globals with a computed initial value restart the program. Assembly functions are not patched.

## Tests

```sh
go test ./...                               # unit tests
go test -tags e2e -v ./e2e                  # end to end: real programs under hgo
GO=go1.26.12 go test -tags e2e -v ./e2e     # with another toolchain
```

The end-to-end tests run real programs under hgo and check every edit over HTTP:

| Test | What it does |
|---|---|
| `TestSoak` | flips a trampoline 20,000 times while 8 goroutines call the function and the GC runs |
| `TestGraft` | patches a hot function 40 times under the same load |
| `TestServer` | 24 typical edits to `examples/server`, checking that state survives each patch |
| `TestNewGlobal` | adds a global, then edits its user: the value must carry on |
| `TestWorkspace`, `TestBuildFlags`, `TestCgo`, `TestRace` | a `go.work` workspace of two modules, `-tags` and `-ldflags -X`, a cgo main package (restarts), and `-race` (refused) |
| `TestPoolFull` | fills the code pool and checks that hgo restarts and patching goes on |
| `TestGoHTTPBin`, `TestGlance` | edits to two open-source programs, cloned unmodified at pinned commits |

`HOTGRAFT_FLIPS`, `HOTGRAFT_ROUNDS`, `HOTGRAFT_DURATION` (graft soak, in seconds) and `HOTGRAFT_E2E_REPORT` (a markdown file for the results) adjust them. CI runs the suite on macOS (Apple silicon and Intel), Linux amd64 and Linux arm64 with each supported Go version.

## Contributing

Issues and pull requests are welcome. Bug reports are most useful with the `hgo` output and a small program that shows the problem. Run `go test ./...` and the e2e suite before sending a change.

## License

[Apache-2.0](LICENSE). `internal/goloader` is a modified copy of [pkujhd/goloader](https://github.com/pkujhd/goloader) (Apache-2.0), and `internal/goloader/toolchain` is generated from the Go sources (BSD-3-Clause). See [NOTICE](NOTICE).

<p align="center">
  <a href="https://hamdiwanis.github.io/hotgraft/">
    <img src="docs/public/logo.svg" alt="hotgraft" width="440">
  </a>
</p>

<h3 align="center">Hot reload for Go</h3>

<p align="center">
  Save a file and your running program picks up the new code in about 50 ms,<br>
  with every goroutine, connection and in-memory value still in place.
</p>

<p align="center">
  <a href="https://github.com/hamdiwanis/hotgraft/actions/workflows/ci.yml"><img src="https://github.com/hamdiwanis/hotgraft/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/hamdiwanis/hotgraft/releases/latest"><img src="https://img.shields.io/github/v/release/hamdiwanis/hotgraft?color=ff7900" alt="Release"></a>
  <a href="https://pkg.go.dev/github.com/hamdiwanis/hotgraft"><img src="https://pkg.go.dev/badge/github.com/hamdiwanis/hotgraft.svg" alt="Go Reference"></a>
  <img src="https://img.shields.io/badge/go-1.25%20%7C%201.26%20%7C%201.27%20%7C%201.28rc-00ADD8" alt="Go 1.25, 1.26, 1.27 and the 1.28 release candidate">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
</p>

<p align="center">
  <a href="https://hamdiwanis.github.io/hotgraft/"><b>Documentation</b></a> ·
  <a href="https://hamdiwanis.github.io/hotgraft/getting-started">Getting started</a> ·
  <a href="https://hamdiwanis.github.io/hotgraft/internals/how-it-works">How it works</a> ·
  <a href="CONTRIBUTING.md">Contributing</a> ·
  <a href="CHANGELOG.md">Changelog</a>
</p>

<p align="center">
  <img src="docs/public/demo.gif" alt="Changing a greeting in main.go and saving: hgo patches the running server in 47 ms and 39 ms, the responses change while the visit count keeps climbing" width="900">
</p>

---

```console
$ hgo run ./cmd/server
hgo › building ./cmd/server
hgo ● watching ./cmd/server · 5 packages · pid 41210
                                                    # edit a handler, save
hgo ✓ patched main.(*Server).hello · 44ms
```

## Why hotgraft?

Restart-on-save tools rebuild and restart your program on every change. That's simple, but each restart throws away whatever the program had built up: caches, sessions, open connections, a game's world, the state you clicked through to reach a bug.

**hotgraft patches the running process instead.** It compiles only the package you changed, loads the new function bodies into the program, and points the old functions at them.

| | Restart on save | **hotgraft** |
|---|---|---|
| Save to running new code | a full build and startup | **40–100 ms** typical |
| In-memory state, connections, goroutines | lost | **kept** |
| Process | new PID | **same PID** |
| Changes it can't patch (a global's type) | restart | restart, automatically |

## Features

- **Fast.** One package compile, a function-level diff and a few milliseconds to load: most patches land in 40–100 ms.
- **State survives.** Same process, same goroutines, same sockets and caches. Only the code changes.
- **Zero setup.** `hgo run` instead of `go run`. Your source files, `go.mod` and `go.work` are never modified.
- **Real Go.** Methods, closures (even ones built at startup), generics, constants (their users in other packages are patched too), new functions, new imports, new globals, and code in any package of your module or workspace.
- **Never worse than a restart.** When a change can't be patched, hgo says why and restarts the program for you.
- **Tests on save.** [`hgo test`](https://hamdiwanis.github.io/hotgraft/guide/hgo-test) runs a package's tests again after each save, in a process that keeps what `TestMain` set up: a database container starts once, not with each run.
- **Fits your tools.** Run a command after each save, rebuild what was made at startup with `reload.OnPatch`, or see what each save did in [VS Code](editors/vscode) or, from JSON events, in another editor.
- **Runtime-aware.** Patched code is registered with the Go runtime: stack traces, `panic`/`recover`, profilers and the GC all work in it.
- **Tested hard.** 20,000 live redirects under load, real open-source programs edited unmodified, and the unit and end-to-end tests on every supported platform and Go version in CI.

## Installation

```sh
go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest
```

From v0.6.0 on, releases also have [binaries](https://hamdiwanis.github.io/hotgraft/getting-started#binaries) for every platform, with checksums and build provenance.

Requires Go 1.25, 1.26 or 1.27. The Go 1.28 release candidate works too, but its support is not final. `hgo` builds without cgo; on macOS the programs it runs need a C compiler (the Xcode command line tools), because the agent uses cgo there.

## Quick start

```sh
cd your/module
hgo run ./cmd/yourapp [args...]
```

Edit any function, save, and the running program uses the new code. To try it on something visual, run the Game of Life demo from this repository and change its `Rule` function while it runs:

```sh
git clone https://github.com/hamdiwanis/hotgraft && cd hotgraft
hgo run ./examples/life
```

`hgo run` takes a package directory or import path, accepts the flags of `go build` (or says why it refuses one, such as `-race`), and works inside `go.work` workspaces. It exits with your program's exit code; at a terminal, it stays after a crash and waits for the fix. See the [command reference](https://hamdiwanis.github.io/hotgraft/guide/cli).

## What patches live

| Change | Result |
|---|---|
| Function and method bodies, closures, generics, constants (and their users in other packages) | ✅ live |
| New functions, new imports (including packages with `init`), new globals, also with a computed value | ✅ live |
| Function signatures, with all callers updated in the same save | ✅ live, unless something could still call the old one |
| A global's initial value, such as a row in a table, if startup didn't use it and the program didn't change it | ✅ live |
| Code in any package of your module or workspace | ✅ live |
| New or changed struct fields | 🔄 automatic restart, or ✅ live with the experimental `-struct-fields` if the program has no old value in use |
| Embedded files | 🔄 automatic restart, or ✅ live if the program [says that it can take them](https://hamdiwanis.github.io/hotgraft/guide/projects#embedded-files-without-a-restart) |
| Renumbered `iota` constants, globals' types, new values for globals that are computed, `init` code, assembly, C code | 🔄 automatic restart |
| Compile errors | ⚠️ shown; the program keeps running the last good code |

Details and tips: [What patches live](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live).

## How it works

<p align="center"><img src="docs/public/diagrams/patch-flow.svg" alt="A save is compiled, diffed against the running code, loaded by the agent, and the old functions jump to the new code; a changed type layout rebuilds and restarts instead" width="860"></p>

1. **Dev build.** `hgo run` builds your program with inlining off and adds a small agent through `go build -overlay`, without touching your files.
2. **Compile on save.** The changed package is compiled on its own against your program's own dependencies, typically in 30–50 ms.
3. **Diff.** Function-level fingerprints of the machine code find exactly what changed, and decide when a restart is needed instead.
4. **Load.** The agent links the new code into the process (using a modified [goloader](https://github.com/pkujhd/goloader)), resolving every reference to the program's own globals and functions, and registers it with the runtime.
5. **Redirect.** Each old function's first instruction becomes a jump to the new code, written so that no goroutine is ever caught mid-instruction: where the jump covers more than one old instruction, only while no paused goroutine would resume inside it.

The full story: [How it works](https://hamdiwanis.github.io/hotgraft/internals/how-it-works) and [Memory and safety](https://hamdiwanis.github.io/hotgraft/internals/memory-and-safety).

## Platform support

| | amd64 | arm64 |
|---|---|---|
| **Linux** | ✅ | ✅ |
| **macOS** | ✅ Intel | ✅ Apple silicon |
| **Windows** | ✅ | ✅ |

Every supported combination runs the unit and end-to-end tests in CI with Go 1.25, 1.26 and 1.27. See [Platforms](https://hamdiwanis.github.io/hotgraft/internals/platforms).

## Documentation

| | |
|---|---|
| [Getting started](https://hamdiwanis.github.io/hotgraft/getting-started) | Install, first patch, using it on your project |
| [Real projects](https://hamdiwanis.github.io/hotgraft/guide/projects) | Workspaces, vendoring, build flags, cgo, embedded files |
| [Debugging](https://hamdiwanis.github.io/hotgraft/guide/debugging) | Attaching a debugger, and saving files meanwhile |
| [Editors](https://hamdiwanis.github.io/hotgraft/guide/editors) | An extension for VS Code, and hgo's events for other editors |
| [Command reference](https://hamdiwanis.github.io/hotgraft/guide/cli) | Every flag, message and environment variable |
| [Troubleshooting](https://hamdiwanis.github.io/hotgraft/guide/troubleshooting) | When an edit doesn't show up, or something restarts |
| [Releases and support](https://hamdiwanis.github.io/hotgraft/project/releases) | Supported versions, what a version number means, checking a download |
| [Internals](https://hamdiwanis.github.io/hotgraft/internals/how-it-works) | Loading, redirecting, the code pool, Go version support |

## Status

hotgraft is **alpha** and meant for development only: dev builds run without inlining, and patched code is never freed (a process holds about 3,000 patches before hgo restarts it). Don't use it on production processes.

## Contributing

Bug reports, fixes and tests are welcome. Questions and ideas go in [Discussions](https://github.com/hamdiwanis/hotgraft/discussions). Start with [CONTRIBUTING.md](CONTRIBUTING.md); for security problems, see [SECURITY.md](SECURITY.md). This project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

```sh
go test ./cmd/hgo ./internal/archives ./internal/build ./internal/debuginfo ./internal/diff ./internal/goloader/link ./internal/goloader/mmap ./internal/goloader/obj ./internal/onpatch ./internal/proto ./internal/release ./reload ./e2e/gotest ./e2e/replay
go test -gcflags=all=-l "-ldflags=-checklinkname=0 -s=false" ./agent ./internal/heap ./internal/trampoline
go test -timeout 30m -tags e2e -v ./e2e      # end to end: real programs, real edits
```

## License

hotgraft is licensed under the [Apache License 2.0](LICENSE).

It includes a modified copy of [pkujhd/goloader](https://github.com/pkujhd/goloader) (Apache-2.0) and code from the [Go](https://go.dev) toolchain and `golang.org/x/arch` (BSD-3-Clause). See [NOTICE](NOTICE).

<p align="center"><img src="docs/assets/logo.svg" alt="hotgraft" width="480"></p>

# hotgraft

Save a Go file and the running process swaps in the new function bodies in under a second, keeping all in-memory state.

> **Status: pre-alpha prototype.** This is a feasibility spike. It works on macOS arm64 and Linux arm64 for the example program; expect sharp edges everywhere else. The API, CLI and scope will change.

## What it does

- Builds your program in dev mode and runs it.
- Watches your module's packages. On save it compiles the changed package (about 40 ms), finds the functions whose bodies changed, loads the new code into the running process and redirects the old functions to it.
- Every goroutine, global and heap object stays as it was: no restart.
- If a change cannot be hot-patched (a type or global changed shape), it rebuilds and restarts instead.

Scope: function and method bodies, including closures, generics, new helpers and calls into packages the program did not use before. Type and global changes restart. See [docs/real-app-trial.md](docs/real-app-trial.md) for 22 typical edits and what each does. Development use only, not production hotfixes.

## Try it (spike)

Requires Go 1.25, 1.26 or 1.27, which must also be the toolchain used for the program.

```sh
go1.25.14 build -o bin/hgo ./cmd/hgo
./bin/hgo run -go go1.25.14 ./examples/counter
```

Or the demo, a coloured Game of Life in the terminal:

```sh
./bin/hgo run -go go1.25.14 ./examples/life
```

Edit `Rule` (try `return n == 3 || n == 6`), `Glyph` (colours) or `Title` in `examples/life/main.go` and save: the change is live in about 50 ms, and the board and generation count carry on.

Your own program needs no changes:

```sh
hgo run ./cmd/myapp [args...]
```

`hgo` adds the agent to its dev build only, through `go build -overlay` and a copy of your `go.mod` passed with `-modfile`: your files and `go.mod` are never touched. (Importing `github.com/hamdiwanis/hotgraft/agent` yourself also works, for programs started some other way and patched with `hgo patch`.)

`hgo run` builds with `-gcflags=all=-l -ldflags=-checklinkname=0`: no inlining (so every call reaches the patched function) and runtime linknames for the loader.

## Tests

```sh
go test ./...                               # unit tests
go test -tags e2e -v ./e2e                  # end to end: real programs under hgo
GO=go1.26.12 go test -tags e2e -v ./e2e     # with another toolchain
```

The end-to-end tests in `e2e/`:
- **TestSoak:** flips a trampoline 20,000 times under load.
- **TestGraft:** patches a hot function 40 times while 8 goroutines call it.
- **TestServer:** makes 22 typical edits to `examples/server`.
- **TestGoHTTPBin** and **TestGlance:** edit two open-source programs, cloned unmodified at pinned commits.

`HOTGRAFT_FLIPS`, `HOTGRAFT_ROUNDS`, `HOTGRAFT_DURATION` (graft soak, seconds) and `HOTGRAFT_E2E_REPORT` (a markdown file for the results) adjust them.

## Docs

- [docs/prototype-plan.md](docs/prototype-plan.md): the feasibility spike plan.
- [docs/spike-results.md](docs/spike-results.md): what works, numbers, bugs found.
- [internal/goloader/HOTGRAFT.md](internal/goloader/HOTGRAFT.md): the vendored goloader and its changes.

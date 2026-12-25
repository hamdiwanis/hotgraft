# Contributing to hotgraft

Thanks for your interest in hotgraft. Bug reports, fixes, tests and documentation are all welcome.

## Reporting bugs

Open an [issue](https://github.com/hamdiwanis/hotgraft/issues/new/choose) with:

1. the `hgo` output, ideally with `HOTGRAFT_VERBOSE=1`,
2. `hgo version`, `go version`, and your OS and CPU,
3. the smallest program and edit that show the problem.

A failing edit that patches when it should restart, or the reverse, is a bug too.

Questions, ideas and "how do I…" belong in [Discussions](https://github.com/hamdiwanis/hotgraft/discussions).

Security problems: please don't open a public issue. See [SECURITY.md](https://github.com/hamdiwanis/hotgraft/blob/main/SECURITY.md).

## Development setup

You need Go 1.25 or newer on Linux, macOS or Windows, and git.

```sh
git clone https://github.com/hamdiwanis/hotgraft
cd hotgraft
go build -o bin/hgo ./cmd/hgo
```

## Running tests

```sh
go test ./cmd/hgo ./internal/archives ./internal/build ./internal/diff ./internal/onpatch ./internal/proto ./reload
go test -gcflags=all=-l "-ldflags=-checklinkname=0 -s=false" ./agent ./internal/trampoline
go test -timeout 30m -tags e2e -v ./e2e
```

The tests of the agent and of the jumps patch the test binary itself, so it has to be built the way `hgo` builds a program: hence the flags.

The end-to-end suite builds and runs many programs, so it gets a longer timeout than `go test`'s default 10 minutes, and clones two small open-source programs the first time (cached afterwards). To test another toolchain, set `GO`, for example `GO=go1.26.12`.

Before sending a pull request, also run:

```sh
gofmt -l agent cmd e2e examples internal/archives internal/build internal/diff internal/onpatch internal/proto internal/testprog internal/trampoline reload source.go
go vet -unsafeptr=false ./...
go vet -unsafeptr=false -tags e2e ./e2e
CGO_ENABLED=0 go build -o /dev/null ./cmd/hgo
go build -gcflags=all=-l -ldflags=-checklinkname=0 -o /dev/null ./examples/...
```

`-unsafeptr=false` because the loader and the trampoline turn addresses into pointers on purpose. `hgo` must build without cgo, and the examples must build in dev mode.

## Documentation

The site in `docs/` is built with [VitePress](https://vitepress.dev) and needs Node.js 20 or newer:

```sh
cd docs
npm ci
npm run dev     # live preview at http://localhost:5173/hotgraft/
npm run build   # what CI publishes
```

Pages are plain Markdown. The home page's animations live in `docs/.vitepress/theme`.

## Pull requests

- Keep each pull request to one change, and describe what it fixes and how you checked it.
- Add or extend a test. For behaviour of `hgo run`, an edit in `e2e/server_test.go` is usually the right place; programs that need their own module go in `e2e/edits_test.go`. What the loader has to get right about a piece of Go code can be a line in `agent/agent_test.go`.
- `internal/goloader/toolchain` is generated: change `toolchain/gen` instead of the generated files.
- Changes to `internal/goloader` should be listed in `internal/goloader/HOTGRAFT.md`, which records how this copy differs from upstream.

CI runs the unit and end-to-end tests on Linux, macOS and Windows, amd64 and arm64, with every supported Go version, on every push and pull request and once a week.

## Code of conduct

This project follows the [Code of Conduct](https://github.com/hamdiwanis/hotgraft/blob/main/CODE_OF_CONDUCT.md).

## License

By contributing, you agree that your contributions are licensed under the [Apache License 2.0](https://github.com/hamdiwanis/hotgraft/blob/main/LICENSE).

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
go test ./internal/build ./internal/diff ./internal/proto
go test -gcflags=all=-l -ldflags=-checklinkname=0 ./internal/trampoline
go test -tags e2e -v ./e2e
```

The end-to-end suite takes about 90 seconds and clones two small open-source programs the first time (cached afterwards). To test another toolchain, set `GO`, for example `GO=go1.26.12`.

Before sending a pull request, also run:

```sh
gofmt -l agent cmd e2e examples internal/build internal/diff internal/proto internal/trampoline
go vet ./agent ./cmd/... ./internal/build ./internal/diff ./internal/proto
```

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
- Add or extend a test. For behaviour of `hgo run`, an edit in `e2e/server_test.go` is usually the right place.
- `internal/goloader/toolchain` is generated: change `toolchain/gen` instead of the generated files.
- Changes to `internal/goloader` should be listed in `internal/goloader/HOTGRAFT.md`, which records how this copy differs from upstream.

CI runs the full suite on Linux, macOS and Windows, amd64 and arm64, with every supported Go version.

## Code of conduct

This project follows the [Code of Conduct](https://github.com/hamdiwanis/hotgraft/blob/main/CODE_OF_CONDUCT.md).

## License

By contributing, you agree that your contributions are licensed under the [Apache License 2.0](https://github.com/hamdiwanis/hotgraft/blob/main/LICENSE).

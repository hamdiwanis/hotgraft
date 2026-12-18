# Vendored goloader

This directory is a copy of https://github.com/pkujhd/goloader at commit
2695cfc5350631cc3becc1409162b12a885471b5 (2026-09-15), licensed under the
Apache License 2.0 (see LICENSE).

Changes made for hotgraft:

- Import paths rewritten from `github.com/pkujhd/goloader` to
  `github.com/hamdiwanis/hotgraft/internal/goloader`; `examples/`, `.github/`
  and `go.mod` removed.
- Added `link/hotgraft.go` and the `ReadObjFuncs` wrapper in `link.go`: load
  only named functions from an object and resolve everything else to the host.
- `link/register.go`: host symbols of package `main` are registered too
  (upstream skips them), so patched `main` code uses the host's globals.
- `link/ld.go` `Load`: pins the goroutine to its OS thread. On darwin/arm64 the
  MAP_JIT write/execute toggle is per thread; upstream could switch one thread
  to write mode and the other back, leaving a thread that faults on any loaded
  code.

Building it needs `$GOROOT/src/cmd/objfile`, a copy of `$GOROOT/src/cmd/internal`
(see the goloader README), and `-ldflags=-checklinkname=0`.
- `mmap/mmap_linux_amd64.go`: maps loaded code and data at hint addresses just
  above the host's data (within +-2 GiB), falling back to `MAP_32BIT`, so no
  far-call instruction rewriting is needed.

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

Building it needs only `-ldflags=-checklinkname=0`. Upstream also needed a
copy of `$GOROOT/src/cmd/internal` at `$GOROOT/src/cmd/objfile`; here those
packages are vendored instead (see below).
- `mmap/`: loaded code always comes from a code pool reserved in the
  program's own BSS (`pool.go`, 48 MiB), so it is within direct branch range of
  the host and goloader never generates far-call stubs. Those stubs were unsafe:
  on arm64 `LDR X27, [PC+8]; BR X27` breaks when a goroutine is async-preempted
  between the two instructions (the runtime does not save X27), which hung a
  worker after a few hundred patches; on amd64 the rewritten morestack call
  overflowed the stack. Data is mapped anywhere and checked to be within
  ADRP / RIP-relative range (`near.go`). On darwin/arm64 code is no longer
  MAP_JIT: it is written read-write and made read-execute once at the end of
  `Load`. Pool memory is never unmapped.
- `toolchain/`: the Go toolchain's internal packages that the loader reads
  object files with (`cmd/internal/{goobj,objabi,obj,objfile,...}` and the
  `internal/{abi,buildcfg,goarch,...}` packages they import), copied from Go
  1.25.14 with only import paths rewritten (`toolchain/cmd/...`,
  `toolchain/std/...`) and `std/abi/abi_test.s` dropped. BSD licence in
  `toolchain/LICENSE`. So no GOROOT changes are needed, but the object reader
  now matches Go 1.25's object format; other Go versions need their own copy.
- `obj/instruction.x86.go`: x86 decoding uses the public
  `golang.org/x/arch/x86/x86asm` (pinned to the version Go 1.25.14 vendors)
  instead of finding the toolchain's private copy in the host binary.

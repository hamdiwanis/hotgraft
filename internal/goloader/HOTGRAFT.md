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

Building it needs only `-ldflags=-checklinkname=0` and Go 1.25 to 1.27.
- `mmap/pool.go` also reports its usage (`PoolUsage`) and returns
  `ErrPoolFull` when full; `HOTGRAFT_POOL_LIMIT` caps it for tests. Pool
  memory is never freed (see docs/internals/memory-and-safety.md).
- `libdl/dl_unix.go`: `errors.New` instead of a non-constant `fmt.Errorf`
  format, which `go vet` rejects.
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
- `toolchain/`: the minimum of the Go toolchain needed to read the objects the
  compiler writes, maintained by `toolchain/gen` (see `toolchain/README.md`).
  Replaces upstream's dependency on a copy of `$GOROOT/src/cmd/internal`.
- `link/hostsyms.go`: the program's own symbol table is read with
  `debug/elf` / `debug/macho` instead of `cmd/internal/objfile`.
- `obj/abi.go`: the three ABI numbers previously taken from
  `cmd/internal/obj`.
- Files only built for Go versions before 1.25 or for platforms hotgraft does
  not support (windows, 386, arm, ...) were removed (61 files).
- `obj/instruction.x86.go`: x86 decoding uses `x86asm/`, a copy of the
  decoder from `golang.org/x/arch/x86/x86asm` (the version Go 1.25.14
  vendors), instead of finding the toolchain's private copy in the host
  binary. It is copied rather than required so the agent, which is added to
  the user's build, brings no module dependencies: in a go.work workspace,
  resolving one would make the go command load the whole workspace's module
  graph.
- Upstream's `.gitignore` (editor and tool folders) was dropped; the
  repository's own `.gitignore` applies.

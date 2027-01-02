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

Building it needs only `-ldflags=-checklinkname=0` and Go 1.25 to 1.27, or the
Go 1.28 release candidate.
- `mmap/pool.go` also reports its usage (`PoolUsage`) and which addresses it
  has (`InPool`), and returns
  `ErrPoolFull` when full; `HOTGRAFT_POOL_LIMIT` caps it for tests. Pool
  memory is never freed (see docs/internals/memory-and-safety.md).
- `libdl/dl_unix.go`: `errors.New` instead of a non-constant `fmt.Errorf`
  format, which `go vet` rejects.
- `mmap/`: loaded code always comes from a code pool reserved in the
  program's own BSS (`pool.go`, 48 MiB), so it is within direct branch range of
  the host and Go code never needs a far-call stub. Those stubs were unsafe:
  on arm64 `LDR X27, [PC+8]; BR X27` breaks when a goroutine is async-preempted
  between the two instructions (the runtime does not save X27), which hung a
  worker after a few hundred patches; on amd64 the rewritten morestack call
  overflowed the stack. Data is mapped anywhere and checked to be within
  ADRP / RIP-relative range (`near.go`), or in the pool if nothing there is free. On darwin/arm64 code is no longer
  MAP_JIT: it is written read-write and made read-execute once at the end of
  `Load`. Pool memory is never unmapped.
- `toolchain/`: the minimum of the Go toolchain needed to read the objects the
  compiler writes, maintained by `toolchain/gen` (see `toolchain/README.md`).
  Replaces upstream's dependency on a copy of `$GOROOT/src/cmd/internal`.
- `link/hostsyms.go`: the program's own symbol table is read with
  `debug/elf` / `debug/macho` instead of `cmd/internal/objfile`.
- `link/hostsyms.go` `HostCode`: the program's code as it is in its file, to
  tell what a debugger changed in memory. `regSymbol` notes where it is.
- `link/layout.go`: gives a type of the program another layout in place, for
  `-struct-fields`. `link/value.go` loads the new descriptor as data, and
  `link/methods.go` takes the types it refers to from the objects. The size of
  a map's descriptor is `mapTypeSize` in `link/module.1.*.go`. Also what
  `internal/heap` needs to know about the program's types.
- `link/hotgraft.go` `ReadObjSymbols` keeps the names of a function's funcdata.
- `link/debug.go` `Bases`: where a module's code and types start, for debug
  information (`internal/debuginfo`).
- `obj/abi.go`: the three ABI numbers previously taken from
  `cmd/internal/obj`.
- Files only built for Go versions before 1.25 or for platforms hotgraft does
  not support (386, arm, ...) were removed (61 files). Windows was among
  them at first; its files are back now that hotgraft supports it.
- `obj/instruction.x86.go`: x86 decoding uses `x86asm/`, a copy of the
  decoder from `golang.org/x/arch/x86/x86asm` (the version Go 1.25.14
  vendors), instead of finding the toolchain's private copy in the host
  binary. It is copied rather than required so the agent, which is added to
  the user's build, brings no module dependencies: in a go.work workspace,
  resolving one would make the go command load the whole workspace's module
  graph.
- Upstream's `.gitignore` (editor and tool folders) was dropped; the
  repository's own `.gitignore` applies.
- `link/hosttypes.go`: the host's type descriptors and itabs are found by the
  hash of the symbol name that the compiler puts in each descriptor. Upstream
  registered them under names it made with `reflect`, which are ambiguous
  (`main.row·1`, `main.row·2` and `main.row` are the same) and were wrong for
  some types (`chan (<-chan int)`, interfaces with unexported methods).
  Descriptors without the functions to compare values (`noalg.`, weak ones) are
  never used. An itab that the host made at run time is found too.
  `typelinksRegister` and `regsiterItablinks` are gone, and in `relocate.go`
  the case for itabs with `R_USEIFACEMETHOD`, which did the same for some.
- `link/relocate.go`, `link/hosttypes.go` `offsetOf`, `setTypemap`: an offset to a
  type outside the module goes through the module's `typemap`, with a number
  that stands for the type. Upstream loaded a second descriptor instead, so the
  func types in the method table of a patch's type were not the host's.
- `link/hosttypes.go` `sortTypes`: type descriptors are laid out sorted by
  their string, as cmd/link does. `reflect` finds the types it is asked to make
  with a binary search, and made another if it missed. A type that it had made
  before a patch brought it is refused (`RestartError`).
- `link/faults.go`: on Windows, a nil dereference in loaded code is a panic. The
  runtime takes only faults between `text` and `etext` of the first module for
  those of Go code, so `Load` moves `etext` up. `link/init.1.21.go` compares
  with the original one.
- `link/methods.go`, `mmap/unprotect_*.go`: methods that cmd/link left out of
  the host, and that the patch makes callable, are loaded and entered in the
  host's descriptors and itabs, by the rules of cmd/link's `deadcode.go`. Those
  entries lead to code in the pool, as offsets from the start of the host's
  code; for func types new to the host its `typemap` is used.
- `link/linkname.iface.1.23.go`: `itabLock` points at the runtime's own lock
  and `itabTablePtr` at the runtime's `itabTable` variable. Upstream copied
  the lock word (so `itabAdd` ran under a private lock, racing `getitab`) and
  the table pointer (which `itabAdd` replaces when the table grows).
  `iface.1.10.go` reads the table through the pointer.
- `link/relocate.go` `relocateCALLARM`: an arm64 `BL` beyond its ±128 MiB
  range makes the program restart (`TooFar`). Upstream switched to an
  `LDR X27; BR X27` stub past 32 MiB, which is unsafe: a goroutine
  async-preempted on the `BR` resumes with X27 clobbered and branches to
  itself forever. Assembly, which is never preempted, has such a stub, with
  X16 like the Go linker's: on macOS it calls libc, 2 GiB away. `expandFunc`
  makes room for it in assembly only.
- `link/ld.go`: `CodeModule.Types` records the type descriptors and itabs a
  module placed (like `Globals` for variables), so later patches link to
  them instead of loading a second copy, which the runtime would treat as a
  different type. A failed data mapping in `Load` unmaps the code segment
  (upstream unmapped the still-nil data segment).
- `link/register.go` `RegSymbol`: on Linux the symbol table is read from
  `/proc/self/exe`, the running image, even if the file at the program's path
  was replaced. A failed read stops there, and `addLinkName`'s panic on
  missing runtime symbols (a binary linked with `-s`) becomes an error
  (`addLinkNameChecked`). `checkRunningImage` compares a sample of the file's
  functions with `runtime.FuncForPC` and refuses a file that is not the
  running program (rebuilt since it started).
- `link/hotgraft.go`: package paths are escaped as in symbol names
  (`obj.PathToPrefix`, e.g. `lib%2ev1` for `lib.v1`) when looking up
  `..inittask` and package symbols, and packages whose init tasks are pulled
  in through another package's (`R_INITORDER`) are recorded as initialized
  too. `link.go` exports `PathToPrefix`.
- `link/init.1.21.go` `initOrder`: every loaded package is initialized, each
  after the ones it imports. Upstream followed the imports of one package that
  no other loaded package imports; with several of those it picked one at
  random and the variables of the others' packages stayed zero.
- `mmap/pool.go`: the pool is aligned to the system page size (at least
  16 KiB; 64 KiB on some linux/arm64 systems) rather than a fixed 16 KiB,
  with 64 KiB of slack in the reserved array.
- `libdl/dl_nocgo.go` and `mmap/near_darwin_nocgo.go`: stubs for builds
  without cgo, so `hgo` (which only reads objects) builds with
  `CGO_ENABLED=0`. A program built that way on darwin cannot load code, and
  without cgo no shared library can be opened.
- `obj/readobj*.go`, `link/ld.go`, `link/hotgraft.go` `isTypelink`: weak type
  definitions (`SymFlagWeakDef`, from Go 1.28) are told apart. The compiler
  marks the descriptor of a type so if the package only allocates it, and
  leaves out the functions that compare and hash the values. A full definition
  in another loaded package replaces a weak one, and a weak one is neither in
  the module's type links nor in `CodeModule.Types`. A later patch linked to
  such a descriptor panicked when it compared the values.
- Files for Go 1.27 (`*.1.27.go`) are also built for Go 1.28, whose runtime
  structures are the same as of go1.28rc1.
- `link/deferreturn.go`: the offset of a function's `runtime.deferreturn` call
  is recorded as cmd/link does it, for every function that has one. Upstream
  skipped functions with few funcdata entries, such as one without parameters
  that defers in a loop, and a panic recovered there ended the program with
  "no deferreturn".
- `link/hotgraft.go` `LeftOutMaps`: refuse code that uses a global map which
  the host was linked without (`cmd/link` drops the outlined `map.init`
  functions of unused maps). Its package's init is over, so it would be empty.
  `leftOutVars` is the same for a variable that points to something init stores
  a part of: the linker drops only the variable, and the code would get another
  something, without that part.
  Neither looks at those that the caller fills itself (`ReadObjFuncs`'s last
  parameter), which are loaded as zero.
- `link/hotgraft.go` `ReadObjFuncs` takes the packages that the patched one
  imports: those new to the host are loaded and initialized even if no code
  refers to them (`import _ "x"`).
- `ReadObjFuncs` can patch several packages at once: symbols are resolved in
  the order the packages were read, the first one last, so the patched ones'
  definitions win over an archive's (`link/readobj.go`; it was random). An
  init task that ran but has no symbol in the host, because an earlier patch
  brought the package, is replaced by one that says so: upstream ran it again
  with the init of the next new package that imports it.
- `link/hotgraft.go` `hostHasPackage`: whether the init of a package ran is
  told by the functions that its init task calls. Symbols with the package's
  name can come from the runtime (`go:linkname`), which has some for
  `os/signal` and `runtime/trace` in every program.
- `link/hotgraft.go` `HostUses` lists what init code of new packages refers to
  in the host.
- `link/hotgraft.go` `InitUses` lists all that code refers to that has to run
  before the rest of a patch, for a patch that changes the layout of a type.
- `link/hotgraft.go` `MethodNames` lists the methods in a type descriptor of
  the process, and `obj/dynamic.go` reads what a compiled package can find
  methods by at run time (interface types, lookups by name): hgo restarts if
  the descriptor lacks a method that code would look for.
- `obj/builtin.go`: a reference to a builtin that this Go version's list
  does not have gets a made-up name. `hgo` built with an older Go than the
  program's panicked there, though it needs the names for comparisons only.
- `obj/unnamed.go`: a type of another package that is only the type of a
  variable has no name in the object. Upstream ignored that, so the garbage
  collector did not scan the variable, and freed what it pointed to. The archive
  of the type's package is asked for now. `link/gcdata.go` refuses a variable
  with pointers whose type is not known, and `sortSym` keeps all variables at an
  offset: one of size zero could hide the next.
- `link/ld.go` `addSymbol` returns the symbol, not its type's. The type of a
  variable of size zero got the wrong address.
- `link/ld.go`: string constants are placed with the module's data. Upstream put
  them on the heap, out of the reach of the instructions that read them, and its
  replacements for those load eight bytes, whatever the width, and compare with
  the wrong operand.
- `obj/defines.go`: the names that a compiled package defines for others with
  `go:linkname`, for `hgo` to find the archive that has a symbol.
- `obj/lines.go`: the source line of each instruction of a function in an
  object, for `hgo` to see in which order `main` calls others.
- `link/value.go`: `ReadObjFuncs` also takes `ValueOf(name)`, the initial value
  of a variable the host has. It is loaded as data under that name, and
  `CodeModule.Values` has its address. `CodeModule.Data` is the memory that values
  of a module are in, and `HostData` that of the host. `HostTypes` finds the
  types and itabs that a value refers to. `UnprotectData` makes data of the host
  writable for a moment, also if it is read-only.
- `link/ld.go`: a module may have data only. `buildModule` indexed an empty
  table of functions.
- `link/ld.go`, `link/utils.go`: on amd64 the space behind a function is filled
  with INT3, as the Go linker does, and not with NOPs. `internal/trampoline`
  tells it from the function's instructions by that.
- `obj/readobj.1.16.go`, `link/hotgraft.go`: `ReadObjFuncs` refuses code that
  uses a C function of its package that the host was linked without. cgo declares
  it as a variable of one byte, which was loaded in its place, and the call ran
  that.
- `link/value.go`: `ReadObjFuncs` takes `Made` in place of the names of variables
  that are computed. Its functions share a variable `X·value` of the module for
  one that the host has, so that the host's is only written with the jumps.
- `link/hotgraft.go`: no variable is at the start of a module's memory. Package
  syscall keeps that address on macOS, and it looked like a pointer to the
  variable.

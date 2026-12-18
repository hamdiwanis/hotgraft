# Spike results

## Week 1: trampoline only (2026-12-18)

Goal: at runtime, redirect `main.Render` to `main.RenderV2` (already compiled into the binary), keep all state, and undo it. This tests page protection, W^X, jump encoding and cache flushing, with no linking involved.

Code: `internal/trampoline`, `examples/counter`, `scripts/soak.sh`.

### Results

| Platform | How tested | Patch + undo | Soak (8 goroutines calling, GC loop, `GOGC=10`) |
|---|---|---|---|
| macOS arm64 (Apple Silicon, macOS 27.2) | native, Go 1.27.5 and 1.25.14 | ✅ ~0.1-0.7 ms, state kept | ✅ 20,000 flips, ~200M calls, no crash |
| Linux arm64 | native kernel (OrbStack container), Go 1.27.5 | ✅ | ✅ 20,000 flips, ~325M calls, no crash |
| Linux amd64 | x86 emulated by Rosetta (OrbStack) | ✅ | ❌ with 8 concurrent callers: write fault on the code page right after a successful `mprotect(RWX)`. Clean with 0 or 1 caller. |
| Linux amd64 | real hardware | not yet run | CI workflow `.github/workflows/spike.yml` runs it on `ubuntu-latest` (manual trigger only for now) |

The amd64 failure is most likely Rosetta: it write-protects pages it has translated, to catch self-modifying code, and that races with our `mprotect` while other threads run the page. Real x86 hardware has to confirm this before amd64 counts as passing.

### What we learned

1. **macOS arm64: do not make the code page writable in place.** The plan's first idea (`mach_vm_protect` with `VM_PROT_COPY` to RW, write, then back to RX) hangs the process. Apple Silicon pages are 16 KiB, so the page holding `main.Render` also held the cgo writer function itself. Once the page was RW (no X), the writer faulted on its own next instruction, forever. Any other thread running code on that page would fault the same way. RWX with `VM_PROT_COPY` is refused.
   **What works:** copy the page(s) into a scratch region, patch the copy, make it RX, then `mach_vm_remap(VM_FLAGS_FIXED | VM_FLAGS_OVERWRITE)` it over the original address. The code never stops being executable, and the swap happens under the VM map lock. Code signing did not kill the process: `go build` binaries are ad-hoc signed without the hardened runtime, and no entitlement was needed.
2. **Anonymous memory can be RX on macOS arm64 without `MAP_JIT`** in a non-hardened process (the scratch page above). This is good news for week 2, since loaded code may not need `MAP_JIT` at all. Recheck once loaded code runs from it.
3. **Use short PC-relative jumps.** Small Go functions are 16 bytes (`x + 1` plus `RET`, padded), so a 20-byte absolute arm64 jump overwrote the next function. The trampoline now uses `B rel26` (4 bytes, ±128 MiB) on arm64 and `JMP rel32` (5 bytes) on amd64, and falls back to absolute jumps only when out of range. It refuses functions shorter than the jump (checked with `runtime.FuncForPC`). Week 2 must keep loaded code within ±128 MiB of the binary's text, or use a jump island.
4. **Write the jump in one atomic store.** On Linux the jump goes in with a single aligned 8-byte atomic store (Go aligns function entries), so a core running the function sees either the old or the new instruction. On darwin the page remap is atomic anyway.
5. **Inlining is confirmed as a silent failure.** Built without `-gcflags=all=-l`, patching `Label` "succeeds" but nothing changes, because callers have their own inlined copy. The tool must enforce the flag or detect inlined call sites.
6. **No cgo needed on Linux.** The arm64 cache flush is 20 lines of assembly (`DC CVAU` / `IC IVAU` encoded as `WORD`). macOS still uses cgo for the Mach calls. It could move to `cgo_import_dynamic` later, the way `x/sys/unix` does.
7. `-ldflags=-checklinkname=0` was not needed for week 1. No runtime internals are touched yet; that starts with registering loaded code in week 2.

### Still open from week 1

- Linux amd64 on real hardware (CI run, or a cloud VM).
- The patch happens while goroutines run the old function. Stack frames already inside the old body finish on the old code, which is safe because the old code is never freed. Not yet tested: a goroutine parked exactly at the function's first instruction while it is rewritten. The atomic store and remap should cover this; the soak has not shown a problem on arm64.

### Next (week 2)

Edit `Render` in source, compile the changed package into an object, load it with goloader (or a minimal loader) so that it links against the host's symbols and globals, register its pclntab and GC metadata, and redirect with this trampoline.

## Week 2: loading real compiled code (2026-12-18)

Goal: edit `Render` in the source of a running program, compile only that package, load the new body in-process so it links against the host's globals, types and functions, and redirect the old function to it.

Code: `agent` (in-process, one-line import), `internal/build` (compiles the package with `go tool compile`), `cmd/hotgraft patch`, `internal/goloader` (vendored goloader with hotgraft changes, see `internal/goloader/HOTGRAFT.md`), `scripts/graft-test.sh`.

Setup: Go 1.25.14 with `$GOROOT/src/cmd/objfile` (a copy of `cmd/internal`, which goloader needs). Host built with `-gcflags=all=-l -ldflags=-checklinkname=0`.

### Results (macOS arm64)

- **It works end to end.** Edit the source, run `hotgraft patch -pid N -funcs main.Render ./examples/counter`, and the running program prints the new output on the next tick. Counter, events slice and map are intact, with the same PID.
- **Stress:** 40 consecutive patches of 4 different bodies while 8 goroutines call `Render` and the GC loops (`GOGC=10`). About 422M calls ran through loaded code, with no crash and correct output from every variant. The new bodies write a host global, call a host function, create closures, and allocate slices and maps.
- **Latency:** 0.51-0.63 s from save to patched, of which compiling is about 0.4-0.55 s (`go list -export -deps` plus `go tool compile`). The agent side (read object, load, register, redirect) takes 1.5-25 ms; the first patch pays about 12 ms to read the host symbol table.
- **Panics** in patched code show the right function and `file:line` in the stack trace.

### Bugs found and fixed

1. **goloader skipped the host's `main.*` symbols** because it was built to load a new `main`. Patched code needs the host's globals, so they are registered now.
2. **MAP_JIT thread mix-up (goloader, darwin/arm64).** `Load` switched one OS thread to JIT write mode and could switch a different one back, when the goroutine migrated between threads. Any goroutine later scheduled on the first thread got SIGBUS on loaded code. Fixed with `runtime.LockOSThread` around `Load`.
3. **Funcdata at offset 0 read as "absent"**, giving `fatal error: missing stackmap` on the first GC that scanned a patched frame. My `ReadObjFuncs` skipped goloader's segment prelude, which reserves the first word. Fixed.
4. **Name collisions with per-compile symbols.** `main..stmp_N` (boxed constants) and closures such as `Render.func1` are numbered per compilation, so the patch's names resolved to unrelated host symbols: `Sprintf("%d", 4)` printed 30. The patched package's `pkg..*` symbols and the patched functions' own closures and wrappers are now always loaded from the new object.

### Limitations found

- **Calling a function the host never linked fails.** The linker drops unused code, so a patch that calls, for example, `fmt.Sprint` when the original program never did gets `unresolved symbols: [fmt.Sprint]`. The agent refuses the patch cleanly. Options for later: keep the whole package in dev builds, or load the missing function from its package archive too.
- Functions to patch are named by hand (`-funcs`). Detecting changed functions is next.
- Only one package (the one compiled) can change per patch. New functions, type changes and global changes are out of scope, as planned.
- Not yet tested on Linux. `internal/goloader` builds for Linux, but the agent and loader have only run on macOS arm64.

### Next (week 3)

- Run the week-2 test on Linux arm64 (native container) and real Linux amd64 (CI, manual trigger).
- Cut compile time: cache the importcfg (`go list` costs a large share) and keep the toolchain warm.
- Detect changed functions automatically (diff function bodies between the previous and new object).
- `hotgraft run`: build in dev mode, start the program, watch files, patch on save.

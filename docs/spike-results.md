# Spike results

> The `scripts/` named below were later replaced by Go tests in `e2e/` (`TestSoak`, `TestGraft`, `TestServer`); see the README.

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

## Week 3: the dev loop (2026-12-18)

Code: `cmd/hotgraft run`, `internal/diff`, the importcfg cache in `internal/build`, `scripts/setup-goroot.sh`.

### Results

- **Save to live code in about 40-55 ms** on macOS arm64. `go list` cost about 330 ms of the earlier 0.5 s; compiling itself is about 30-40 ms. The package info and importcfg are now cached (in memory and under the user cache dir) and reused while the package's files and imports are unchanged, which a quick import-only parse checks. Only the first patch pays for `go list`.
- **Changed functions are detected automatically.** Each function's machine code and relocations are hashed and compared with the object that is currently running. References to per-compile symbols (`pkg..stmp_N`) are hashed by content, so edits elsewhere don't cause false positives. A changed closure patches its enclosing function.
- **`hotgraft run DIR`** builds in dev mode, starts the program, records a baseline object, polls the package's `.go` files every 50 ms, and patches on save. Tested edit by edit:

| Edit | Result |
|---|---|
| Change a function body | that function patched, 49 ms |
| Comment-only change that shifts line numbers | "no function bodies changed" |
| Add a new helper and call it | caller patched, helper loaded automatically, 37 ms |
| Change only a callee | only the callee patched, 38 ms |
| Change a struct type | detected; program rebuilt and restarted (state lost), then hot patching resumes |
| Compile error | error shown, program keeps running |

- **Linux arm64 (native):** the week-2 graft test passes 12 of 12 patches with 8 workers and a GC loop.
- **Linux amd64 (Rosetta emulation):** 8 of 8 patches pass with no concurrent callers, after placing loaded code near the host (below). With concurrent callers, Rosetta's self-modifying-code race from week 1 is still the open question; real hardware is needed (CI, manual trigger).

### Bug fixed

- **linux/amd64: loaded code far from the host.** goloader relies on `MAP_32BIT`, which Rosetta ignores, so code landed at `0x7fff…`. goloader then rewrote far calls into trampolines, and that broke the `morestack` prologue: the stack grew until it overflowed. The loader now maps code and data at hint addresses just above the host's data, within ±2 GiB, falling back to `MAP_32BIT`. No instruction rewriting is needed, and the trampoline gets a 5-byte jump. This also covers PIE binaries.

### Where the spike stands against the go/no-go criteria

| Criterion | macOS arm64 | Linux amd64 |
|---|---|---|
| Edit + save shows new behaviour, state kept, same PID | ✅ | ✅ emulated, single-threaded |
| Under 1 s save to live | ✅ ~50 ms | ✅ functionally (emulated compile is slow) |
| 50 patches + 10-min soak, 8 goroutines, GC | ✅ 40-patch graft test and 20k-flip soak; a full 10-min soak is not yet run | ⏳ needs real hardware |
| New code uses host globals and functions | ✅ | ✅ |
| At most a one-line import + dev flags | ✅ | ✅ |

Open before calling it a "go":
1. Real Linux amd64 run of the soak and graft tests (`gh workflow run spike`).
2. A 10-minute soak of repeated patches under load.
3. Known limits to design around: calls to functions the host never linked (dead-code eliminated) fail; only one package is watched; `cmd/objfile` must exist in GOROOT, a goloader requirement worth replacing with a vendored copy of the object reader.

## Week 3, part 2: demo and soak (2026-12-18)

### Demo: `examples/life`

A coloured Game of Life in the terminal, with no dependencies. Run `hotgraft run ./examples/life` and edit `Rule`, `Glyph` or `Title`. Tested by script on macOS arm64: title and colours changed in 55-60 ms, and the HighLife rule (`n == 3 || n == 6`) in 39-43 ms. The generation count carried straight on across edits (0 → 19 → 38 → 52).

Fix found by the demo: patch objects are now compiled with `-l`, like the host. Without it, the patch compile inlined the edited small functions into their callers, so unchanged callers (`Frame`, `Step`) looked changed and were patched too. Now only the edited function is patched.

### Soak found a hang: far-call stubs (fixed)

The first 10-minute soak (933 patches, 8 workers, GC loop) applied every patch correctly, but the program could not exit: one worker spun forever at `+0x11c` of a loaded `Render`. That is past the end of the 0x100-byte function, inside a stub goloader appends. On arm64, when a call target is beyond ±128 MiB, goloader routes it through `LDR X27, [PC+8]; BR X27`. Go's async preemption does not save X27 (reserved for the assembler), so a goroutine preempted between those two instructions jumps to garbage. It only appears after enough patches have pushed loaded code beyond branch range of the binary; that one was about 1.2 GiB away. The same family of rewriting is what broke amd64's morestack.

Fix: never generate far code.
- **Code** comes from a 48 MiB pool reserved as a zero-filled array in the program's own BSS. It costs no file size or memory until used, and the linker places it right after the code. On first use the pool's pages are replaced with an anonymous mapping that can be made executable. Every call between host and loaded code is a direct `BL`/`CALL`, and the redirect is a 4-byte `B` (arm64) or 5-byte `JMP` (amd64). When the pool fills, the agent refuses the patch with "restart to continue". At about 40 KiB per patch that is roughly 1,200 patches per run.
- Two approaches that failed first, for the record. Probing for free pages next to the binary on macOS: the runtime and malloc reserve the space just above it (one probe took about 90,000 tries and 240 ms), and the space below it is outside the task's map (`KERN_INVALID_ADDRESS`). `mmap` hints: macOS returns the nearest free address, which is far away.
- **Data** is mapped normally and checked to be within ADRP (±4 GiB) or RIP-relative (±2 GiB) range.
- On macOS, loaded code no longer uses `MAP_JIT`. It is written read-write and made read-execute once at the end of `Load`.

After the fix: 4 × 150 fast patches (8 workers, GC loop) on macOS arm64 and 150 on native Linux arm64, all with clean shutdown. On emulated Linux amd64, 20 patches with 4 concurrent callers now pass too. The week-1 millisecond flip soak still fails under Rosetta; it rewrites the host's code a thousand times a second, so that question still needs real hardware.

### 10-minute soak, after the fix (macOS arm64)

`DURATION=600 PAUSE=0.2 WORKERS=8 ./scripts/graft-test.sh`: **811 patches** of 4 rotating bodies in 10 minutes, with 8 goroutines calling `Render` (about 4.6 billion calls into patched code) and a GC loop at `GOGC=10`. No crash, every variant printed correct values, and the program **shut down cleanly**. Each patch took 48-56 ms. Memory grew from 28 MB to 72 MB (about 55 KiB per patch), because loaded modules are never freed. That is fine for a dev session; freeing modules no goroutine is still running is a later improvement.

Go/no-go on macOS arm64: all five criteria met. Linux arm64: met in shorter runs. Linux amd64: met under emulation for normal patching; real hardware is still needed for the high-frequency rewrite soak.

### Real hardware (CI) and the amd64 cross-modifying-code fix

One manual run of the `spike` workflow on GitHub runners (commit 66a8402):
- **macOS arm64** and **Linux arm64**: trampoline test, 20,000-flip soak, and the 40-round graft test with 8 workers all pass.
- **Linux amd64 (real x86)**: the trampoline test and the 40-round graft test with 8 workers pass. The 20,000-flip soak **crashed**: a worker calling `Render` jumped to the heap address in its first argument register. So the earlier amd64 failures were never just Rosetta. x86 does not allow changing code another core may be executing, even with one aligned atomic store, because a core that already fetched the old bytes can decode a mix (Intel SDM, cross-modifying code). arm64 explicitly allows swapping one `B` instruction, which is why it never failed.

Fix (`internal/trampoline/stw_linux.go`): on Linux the redirect is written with the world stopped (`runtime.stopTheWorld`, via linkname). Goroutines are parked at safe points, and function prologues are never safe points, so none is paused inside the bytes being replaced. Then `membarrier(PRIVATE_EXPEDITED_SYNC_CORE)` serializes every core before the world restarts. Between stop and start there are only raw syscalls and stores. After the fix, emulated amd64 passes 3 × 5,000 flips with 8 workers and a GC loop; before it crashed within a few hundred. Confirmed on real hardware: a second CI run (commit 99cc1c4) passes the 20,000-flip soak and the 8-worker graft test on Linux amd64, Linux arm64 and macOS arm64. (The first run reported success despite the crash because `soak.sh` piped into `tail`; it now uses `pipefail`.)

**Go/no-go: all criteria met on all three targets.**

Also in this round: the toolchain's object-file packages are vendored under `internal/goloader/toolchain`, so building no longer needs a modified GOROOT. A stock Go 1.25 install works; only `-ldflags=-checklinkname=0` is needed.

### Supporting several Go versions with a small vendored toolchain

Vendoring the toolchain's whole dependency tree took about 20,000 lines, and most of the churn between releases is in `cmd/internal/obj`, of which goloader used three constants. Now `internal/goloader/toolchain` holds only what reading objects needs. It is generated by `toolchain/gen` (see `toolchain/README.md`):
- one shared copy of the object-format reader and helpers (from Go 1.27.5; the format has been `go120ld` since Go 1.20);
- small per-version files for what is renumbered between releases: the built-in function list, relocation types, symbol kinds and FuncIDs;
- a build guard that names the supported range on any other Go version;
- `gen -check` to report shared files a new release changed.

The program's symbol table is read with `debug/elf` and `debug/macho`. goloader files only built for Go < 1.25 or unsupported platforms were removed (61 files). The vendored toolchain is now about 5,900 lines including tables for three versions; about 600 lines each.

Result: **Go 1.25, 1.26 and 1.27 all work.** On macOS, 30 of 30 patches with 8 workers for each version. On Linux arm64 and emulated amd64, each version passes the trampoline test, a 3,000-flip soak and 20 of 20 patches with 8 workers. CI now runs every version on every platform.

## Old patched code is not freed

Loaded code stays in the code pool for the life of the process. Freeing a module is only safe when nothing still uses its code or data:
- no goroutine is running in it or will return into it;
- no closure or method value it created is stored anywhere;
- no string, type or itab it holds is referenced by the heap.

The Go GC does not track memory outside its own heap, so proving this would mean writing our own scan of every stack, global and heap object. A mistake would crash the program much later, far from its cause.

Measured instead, on the e2e programs: **every patch takes one 16 KiB pool page.** That includes patches that load a whole std package the program never linked. So the 48 MiB pool holds about 3,000 patches, and every restart (after a type change, for example) starts with an empty pool. The e2e runs used 96 to 640 KiB.

When the pool does fill up, the agent now asks for a restart, the same as for a type change, and `hgo run` restarts the program on its own. `TestPoolFull` caps the pool at three pages with `HOTGRAFT_POOL_LIMIT` and checks that patching goes on after the restart. Each patch line also shows the pool in use ("code pool N KiB").

## New globals and new packages without a restart

These two changes used to force a restart. Now they patch live:
- **A new global variable with a constant or zero initial value.** The compiler lays out its initial value as data, so it loads with the patch. The diff restarts only when the package's `init` (or a function it calls) refers to the variable, which means the initial value is computed at run time.
- **An import of a package the program never linked, even one with `init` code.** The package's `..inittask` is loaded with the patch, and `Load` runs it, dependencies first, as the program would have at startup. The patched package's own init never runs. `TestServer` imports `expvar` and checks that the variables its init publishes (`cmdline`, `memstats`) are there.

Both depend on a new rule: the agent remembers every global a loaded module holds (`CodeModule.Globals`) and which packages it initialized. Later patches link to that same copy instead of loading a fresh one. Before this, a second patch would have restarted such a variable at zero, and could have run a package's init twice. `TestNewGlobal` adds a counter, calls it three times, edits the function using it, and checks that the count carries on at 4.

`HOTGRAFT_NO_INIT=1` restores the old restart behaviour for packages with init.

## Patch speed on a large package

Measured on glance's 10,000-line package (Apple M-series, Go 1.27). A patch takes **~265 ms**, down from ~290 ms:
- **Compile: ~210 ms.** That's the floor: `go tool compile` already compiles functions in parallel, and Go compiles a whole package at a time. hgo now passes `-c` explicitly, which saves about 10 ms.
- **Diff: ~10–30 ms, was ~36 ms.** Parsed objects are cached by content, so each compilation is parsed once: the new object of one save is the old object of the next.
- **Agent: ~25 ms.** goloader parses the object again inside the program.

Saves are noticed sooner too: hgo now polls every 20 ms instead of 50 ms. Noticing a save takes one poll, and confirming the file stopped changing takes another, so this saves up to about 60 ms before the patch even starts.

Correctness fix found on the way: patches are now compiled with `-lang` set from the module's `go` version, as `go build` does. Without it, a module declaring Go 1.21 got Go 1.22's per-iteration loop variables in patched code but not in its build.

## More of go run

- **`-tags` and `-ldflags`** are passed to the build, and `-tags` to every `go list`. Patches are therefore compiled from the same files, and a `-X` value stays set: patched code uses the program's own variable.
- **Workspaces.** In workspace mode `-modfile` isn't allowed. Instead hgo writes a copy of `go.work` with absolute paths and its agent's module added, and sets `GOWORK` for every go command. The user's `go.work` and `go.mod` files are untouched, and code in any workspace module patches live.
- **cgo.** A package with cgo files can't be compiled by `go tool compile` alone, because cgo generates part of its Go code during `go build`. A save in such a package restarts the program; other packages still patch.
- **`-race`** is refused with an explanation.

A bug found on the way: a string literal changed to another of the same length (`"v1"` to `"v2"`) was not seen as a change. Code reaches a string through a per-compilation header symbol (`pkg..stmp_N`). The fingerprint hashed that header's bytes (a pointer slot and the length) but not the string it points to. Local data is now fingerprinted by its content, recursively. `internal/diff/diff_test.go` covers it.

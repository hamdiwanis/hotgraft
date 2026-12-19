# Changelog

All notable changes to hotgraft. Versions follow [Semantic Versioning](https://semver.org/); before 1.0, minor versions may change behaviour.

## v0.4.1 — 2026-12-19

### Fixed
- A patched function no longer gets a garbage argument when its old version ignored that argument. A goroutine paused in the old version's stack-growth check resumed by jumping into the new version with only the old version's argument registers restored. This rarely crashed busy programs, often inside a map or slice access in the new body. hgo now holds the patch until no goroutine is paused there. Patches between versions that read the same arguments are unaffected.
- A panic raised in a patched function reaches the caller's `recover` again. The loader marked every absent function-data entry as present, so a patched function without defers claimed defer information, and unwinding a panic through it crashed the program with `fatal error: missing deferreturn`.

## v0.4.0 — 2026-12-19

### Fixed
- Changes that used to patch and then behave wrongly now restart: a function or method signature change (even with every caller updated), a type change that only moves fields around (two fields swapped, `*A` to `*B`), a global that changes type at the same size, a changed initial value of a package-level variable, and changed `init` or package initialization code. Closures created during initialization (handlers registered in `init`) still patch live.
- Packages are compiled against the program's latest code of its own packages, so a function another package gained in the same session no longer fails with `undefined`.
- A save across several packages is applied whole or not at all: every changed package is compiled first. A package that failed to compile is tried again with the next save, so its edits are no longer lost.
- If the build for a restart fails, hgo waits for the next save instead of exiting.
- A program that exits before its agent starts no longer hangs hgo.
- Ctrl-C in a terminal reaches the program once (it was delivered twice), and SIGTERM sent to hgo is passed on to the program.
- Functions in packages whose last path element has a dot (`example.com/lib.v1`) patch.
- Functions that call assembly functions patch: hgo passes `-symabis` to the compiler, as `go build` does.
- Range-over-func loop bodies count as part of their function.
- On amd64, a jump that covers more than one instruction is written only when no stopped goroutine would resume inside it. Small leaf functions can be preempted between their first instructions, which crashed under load. The far jump on arm64 is checked the same way.
- arm64: a call out of `BL` range (±128 MiB) fails the patch and asks for a restart, instead of a stub that could hang a preempted goroutine.
- Go 1.27: type assertions in patched code (itab names).
- A patch's redirects are applied together; if one fails, the ones already written are undone.
- Types and itabs a patch loaded are reused by later patches instead of being loaded again.
- The agent refuses a patch and asks for a restart when the program file on disk is not the running program (rebuilt since it started) or has no symbol table, instead of crashing. A panic in the loader is reported instead of taking the program down.
- The code pool is aligned to the system page size (64 KiB pages on some linux/arm64 systems).
- Modules whose go line is older than 1.25 keep their own language rules (loop variables are per-loop before Go 1.22): hgo builds them through a generated `go.work` instead of raising the go line.
- Cached `go list` results are dropped when `go.mod`, `go.sum` or `go.work` change.
- No more `hotgraft-<pid>-*` and `hotgraft-app-<pid>` leftovers in the temp directory: each run uses its own temporary folder and removes it on exit. The agent's socket is removed when the program exits.
- A stuck program can't hang hgo: connecting to the agent and waiting for its answer time out.
- linux/arm64: the code of a patch is flushed from the data cache and invalidated in the instruction caches before it runs. Without this, another core could run stale instructions there, and patched programs crashed now and then under load.
- Windows: hgo could lose the agent's answer ("connection forcibly closed") and restart a program whose patch had applied. The agent now closes its end only after hgo has read the answer.

### Changed
- New output: one line per event, `hgo <mark> <text>`, with details indented under it, and short names (`store.Name`). Colors only on a terminal; `NO_COLOR` turns them off, `FORCE_COLOR` on.
- When a package's API changes (constants, types, variable types, signatures, generic function bodies), the program's packages that import it are recompiled and patched too. Changing an exported constant now updates its users live.
- hgo exits with the program's exit code (128 + signal number if a signal killed it), without an error message of its own.
- `hgo run` takes a directory or an import path; `.go` files are refused with a hint. `-poll` must be greater than zero.
- `-ldflags "-s"` is overridden with `-s=false`, with a warning: patching needs the symbol table.
- Importing the agent needs `-ldflags=-checklinkname=0` on every platform, arm64 included. `hgo run` always passes it.
- `hgo` itself builds with `CGO_ENABLED=0`.

### Added
- `-v` for `hgo run` and `hgo patch`: per-package timings, new functions, packages loaded for a patch and code pool use.
- A function a patch added can be patched again, and called from later patches of other packages.
- Tests for the fixes above, unit tests for `cmd/hgo`, and a trampoline test that redirects a leaf function while goroutines call it. CI vets the whole module, checks that `hgo` builds without cgo and that the examples build in dev mode, and runs once a week.

## v0.3.1 — 2026-12-19

### Fixed
- `hgo help` lists `-poll`, and points to `hgo run -h` and `hgo patch -h` for every flag.
- README links to the documentation site work again.

## v0.3.0 — 2026-12-19

### Added
- **Windows support**, amd64 and arm64 (Windows 10 1803 or newer). The program `hgo run` starts is tied to `hgo` with a job object, so it ends when `hgo` does.
- A documentation site at https://hamdiwanis.github.io/hotgraft/, plus a contributing guide, security policy and issue templates.

### Security
- The agent's socket now lives in a private per-user folder (`$XDG_RUNTIME_DIR/hotgraft`, or `hotgraft-<uid>` in the temp directory) with mode 0700, and the socket itself is 0600. Folders owned by someone else, open to others, or replaced by a symlink are refused. Previously the socket was created directly in the temp directory, which other users could reach on Linux.

### Fixed
- hgo's compile cache is now keyed by the target (`GOOS`, `GOARCH`, `GOAMD64`, ...), so building for another architecture can't pick up archives built for the first.

## v0.2.0 — 2026-12-19

### Added
- New global variables with a constant or zero value patch live, and keep their value across later patches.
- Imports of packages the program never linked, including ones with `init` code, patch live.
- `hgo run -tags` and `-ldflags`, passed to the build and to patch compiles.
- `go.work` workspaces: code in any module of the workspace patches live.
- Intel Macs (darwin/amd64).
- A full code pool restarts the program automatically.

### Changed
- Packages with cgo restart on change; `-race` is refused with an explanation.
- Patches are compiled with the module's language version (`-lang`), as `go build` does.
- Faster diffs on large packages (objects are parsed once and cached).

### Fixed
- A string literal changed to another of the same length wasn't detected.
- A save made while a patch was being applied could be missed.
- In a workspace, the go command could try to download modules of the workspace.

## v0.1.0 — retracted

First release. Retracted because it was tagged on a history that was later rewritten; use v0.2.0 or newer.

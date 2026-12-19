# Changelog

All notable changes to hotgraft. Versions follow [Semantic Versioning](https://semver.org/); before 1.0, minor versions may change behaviour.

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

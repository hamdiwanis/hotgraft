# Third-party trial

Two open-source Go programs, cloned as they are, run under `hgo run` with no changes to their files or `go.mod` (`git status` stays clean throughout). Each edit is saved, checked over HTTP, then reverted. Run on macOS arm64, 2026-12-18.

## go-httpbin (mccutchen/go-httpbin @ 8b1bc14, Go 1.26.12, 5 packages watched)

| Edit | Result |
|---|---|
| Handler: raw string literal | patched, 131 ms |
| Handler: expression change | patched, 97 ms |
| Helper function | patched, 93 ms |
| Middleware closure built at startup | patched (2 functions), 94 ms |
| Generic function (`weightedRandomChoice[T]`) | patched, 101 ms |
| Function in a subpackage (`digest`) | patched, 45 ms |
| Constant used by many functions | patched (9 functions), 106 ms |
| New import of a std package the program never linked (`container/ring`) | patched, 284 ms |
| New import of a never-linked std package with init (`encoding/base32`) | restart, as designed |
| Struct field added | restart, as designed |
| Compile error | refused with the compiler's message; the program keeps running |

11/11 as expected.

## glance (glanceapp/glance @ 15191da, Go 1.27.5, 3 packages watched, offline config)

| Edit | Result |
|---|---|
| Widget `Render` method | patched, about 320 ms |
| HTTP handler | patched, about 280 ms |
| Helper used only at startup | patched (takes effect on the next call) |
| Generic helper, no real change | "no function bodies changed" |
| Compile error | refused, program keeps running |

5/5 as expected. Patches take about 300 ms here, against about 100 ms for go-httpbin, because glance's main package is about 10,000 lines and is compiled whole for each patch.

## Fixes this trial found

- **`//go:embed`.** Patch compiles failed with "build system did not supply embed configuration". The builder now writes the same `-embedcfg` that `go build` writes. Both programs embed their assets.
- **Ctrl-C ignored when hgo runs as a script's background job.** The program was started before hgo caught signals, so it inherited "ignore SIGINT", and hgo then waited for it forever. hgo now catches signals first. If the program still does not exit, hgo kills it after 5 seconds or on a second signal.
- **Program left running when hgo failed to start.** It is now killed.

These are `TestGoHTTPBin` and `TestGlance` in `e2e/`. They clone both programs at the commits above.

## Edits seen while a patch is applied

Porting the harness to Go found one more bug. hgo took a fresh snapshot of the files after each patch, so a save made while a patch was being applied was taken as already handled and never patched. hgo now compares against the snapshot it patched from. go-httpbin then passed 5 runs out of 5; before the fix it missed an edit in about one run in three.

On Go 1.27, adding `encoding/base32` is patched live instead of forcing a restart: the package no longer needs init code there. Both outcomes count as passing for that edit.

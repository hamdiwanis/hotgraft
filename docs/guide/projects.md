# Real projects

`hgo run` takes the same package arguments as `go run` and works with the usual shapes of Go project.

## Several packages

hgo watches every package of your module that the program imports, not just `main`. Each saved package is compiled on its own and patched under its import path. A save that touches several packages patches all of them before reporting.

## Workspaces (`go.work`)

When the package is inside a workspace, hgo patches code in **every module of the workspace**. It doesn't change your `go.work`: it writes a copy with absolute paths and its agent's module added, and points `GOWORK` at the copy for every go command it runs.

```sh
cd ~/src/myworkspace/app
hgo run .            # edits in ../lib patch live too
```

## Build tags and linker flags

```sh
hgo run -tags dev,sqlite -ldflags "-X main.version=dev" ./cmd/server
```

- `-tags` is passed to the build and to every `go list`, so patches are compiled from the same files.
- `-ldflags` are added to hgo's own (`-checklinkname=0`). A value set with `-X` stays set after patches, because patched code uses the program's variable.
- `-race` is refused: patches would not be race-instrumented, and mixing instrumented and plain code gives false reports.

## Embedded files

Packages with `//go:embed` patch normally. hgo gives the compiler the same embed configuration `go build` does. Changing an embedded file itself isn't detected; edit the Go code or restart.

## cgo

A package with cgo files can't be compiled on its own, because cgo generates part of its Go code during `go build`. A save in such a package restarts the program. Other packages still patch live, so keep cgo in a small package of its own.

## Environment

hgo runs the program with your environment. The program's stdin, stdout and stderr are connected to your terminal. Ctrl-C stops the program and hgo; if the program doesn't exit within 5 seconds, or on a second Ctrl-C, hgo kills it.

## Larger packages

A patch recompiles the whole changed package, so its time grows with the package's size:

| Program | Patched package | Patch time |
|---|---|---|
| `examples/server` | a few hundred lines | 40–60 ms |
| go-httpbin | its main handler package | ~100 ms |
| glance | ~10,000 lines | ~265 ms |

The compile is most of it. Splitting a very large package is the main lever.

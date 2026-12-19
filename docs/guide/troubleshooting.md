# Troubleshooting

## My edit didn't change anything

- **Is the code still running in an old frame?** A function that never returns (a `for` loop in `main`, say) keeps running its old body. Move the loop body into a function. See [When does new code run?](what-patches-live.md#when-does-new-code-run)
- **Did hgo print `saved, no function bodies changed`?** The edit compiled to the same code, for example a comment or an unused value.
- **Did another package of the same save fail to compile?** A save is applied whole or not at all. Fix the error and save again: the edits of the failed save are applied with the next one.
- **Is the file in a watched package?** hgo watches the packages of your module or workspace that the program imports. The `watching ... N packages` line says how many.
- **Is the program built by hgo?** A program started any other way isn't watched. Use `hgo run`, or `hgo patch`.

## `program exited before the agent started`

The program exited (or crashed) before its agent began to listen, so there was nothing to patch. Its own output is above the message, and hgo exits with its exit code. Run it with `go run` to see the same failure without hgo.

## `no agent socket at ...`

hgo built and started the program, but its agent never listened. Possible causes:

- `HOTGRAFT=off` is set in your environment.
- The socket folder is refused: `agent disabled: socket folder ...`. hgo refuses a folder that someone else owns, that is a symlink, or that other users can open. Remove the folder and run again.

## `the program file on disk is not the running program`

The agent reads the program's symbol table from its file when the first patch arrives. If that file was rebuilt or replaced since the program started, its addresses no longer match, and the agent refuses to patch and asks for a restart. `hgo run` keeps its binary in a private temporary folder, so this mostly happens with `hgo patch` and a program you rebuilt yourself, on macOS or Windows (on Linux the agent reads the running image through `/proc/self/exe`). Start the program again from the new build.

A similar message, `was the program linked with -s`, means the binary has no symbol table. Build it without `-s` (`hgo run` overrides `-s` for you).

## `hotgraft_supports_go1_X_to_go1_Y_only`

Your Go version is newer (or older) than this release of hotgraft supports. Each Go release changes the object format a little. Use a supported toolchain with `-go`, or update hotgraft. See [Go versions](../internals/go-versions.md).

## Builds fail with `could not import ... (object is [go object ... amd64 ...] expected [... arm64 ...])`

The compile cache holds archives built for another architecture. hotgraft 0.2.0 could do this after building with a different `GOARCH`; later versions key the cache by target. Delete the `hotgraft` folder in your user cache directory (`~/Library/Caches/hotgraft` on macOS, `~/.cache/hotgraft` on Linux, `%LocalAppData%\hotgraft` on Windows).

## The program restarts on every save

Look at the lines under `restarting (state is lost)`; they say why. Common causes:

- `signature changed`: a parameter, result or receiver type changed. Code compiled against the old signature can't call the new body, so this restarts even when every caller was updated.
- `type changed`: a struct's fields changed, including their order, or a type gained a method with a value receiver.
- `initial value changed` or `initialization changed`: a global's initial value, an `init` function or other initialization code changed. It only runs at startup. A closure created in `init` (a handler it registers) still patches live.
- `global changed type`: a package-level variable has a new type.
- `new global set by init`: a global is initialized by a function call. Initialize it lazily ([example](what-patches-live.md#globals-and-state)).
- `uses cgo`: the package uses cgo. Move cgo code into a small package of its own.
- `code pool full`: the pool for patched code is full after about 3,000 patches. The restart empties it.

If the build for a restart fails, hgo shows the error and waits for your next save, with no program running.

## cgo

`hgo` itself builds without cgo (`CGO_ENABLED=0 go install ...` works). The program it runs is a different matter on macOS: the agent writes code through the Mach VM API, which needs cgo, so the program must be built with cgo enabled and a C compiler (the Xcode command line tools). On Linux and Windows the agent needs no cgo; only cgo packages of your own need a C toolchain, as with `go build`.

## Stack traces show odd file names

They shouldn't: patched code is registered with the runtime, so panics, stack traces and profilers show the right function, file and line. If you see otherwise, please [open an issue](https://github.com/hamdiwanis/hotgraft/issues) with the `hgo` output.

## Reporting a bug

The most useful report has:

1. the `hgo` output, ideally with `HOTGRAFT_VERBOSE=1`,
2. `hgo version`, `go version`, and your OS and CPU,
3. the smallest program and edit that show the problem.

[Open an issue](https://github.com/hamdiwanis/hotgraft/issues/new/choose).

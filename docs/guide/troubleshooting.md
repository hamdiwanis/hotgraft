# Troubleshooting

## My edit didn't change anything

- **Is the code still running in an old frame?** A function that never returns (a `for` loop in `main`, say) keeps running its old body. Move the loop body into a function. See [When does new code run?](what-patches-live.md#when-does-new-code-run)
- **Did hgo print `saved, no function bodies changed`?** The edit compiled to the same code, for example a comment or an unused value.
- **Is the file in a watched package?** hgo watches the packages of your module or workspace that the program imports. The `watching ... N package(s)` line says how many.
- **Is the program built by hgo?** A program started any other way isn't watched. Use `hgo run`, or `hgo patch` with `-funcs`.

## `no agent socket at ...`

hgo built and started the program, but its agent never listened. Possible causes:

- The program exits or crashes immediately. Its own output is above the message.
- `HOTGRAFT=off` is set in your environment.
- The socket folder is refused: `agent disabled: socket folder ...`. hgo refuses a folder that someone else owns, that is a symlink, or that other users can open. Remove the folder and run again.

## `hotgraft_supports_go1_X_to_go1_Y_only`

Your Go version is newer (or older) than this release of hotgraft supports. Each Go release changes the object format a little. Use a supported toolchain with `-go`, or update hotgraft. See [Go versions](../internals/go-versions.md).

## Builds fail with `could not import ... (object is [go object ... amd64 ...] expected [... arm64 ...])`

The compile cache holds archives built for another architecture. hotgraft 0.2.0 could do this after building with a different `GOARCH`; later versions key the cache by target. Delete the `hotgraft` folder in your user cache directory (`~/Library/Caches/hotgraft` on macOS, `~/.cache/hotgraft` on Linux, `%LocalAppData%\hotgraft` on Windows).

## The program restarts on every save

Look at the line before `restarting (state is lost)`; it says why. Common causes:

- The package uses cgo: move cgo code into a small package of its own.
- A global is initialized by a function call: initialize it lazily ([example](what-patches-live.md#globals-and-state)).
- The code pool is full after about 3,000 patches: the restart empties it.

## Stack traces show odd file names

They shouldn't: patched code is registered with the runtime, so panics, stack traces and profilers show the right function, file and line. If you see otherwise, please [open an issue](https://github.com/hamdiwanis/hotgraft/issues) with the `hgo` output.

## Reporting a bug

The most useful report has:

1. the `hgo` output, ideally with `HOTGRAFT_VERBOSE=1`,
2. `hgo version`, `go version`, and your OS and CPU,
3. the smallest program and edit that show the problem.

[Open an issue](https://github.com/hamdiwanis/hotgraft/issues/new/choose).

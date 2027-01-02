# Troubleshooting

## My edit didn't change anything

- **Did hgo print `main.loop still runs its old code`?** A function that never returns (a `for` loop in `main`, say) keeps running its old body. Move the loop body into a function, or run [`hgo restart`](cli.md#hgo-restart). See [When does new code run?](what-patches-live.md#when-does-new-code-run)
- **Did hgo print `main.routes is only called at startup`?** The program made something with it when it started, and still has that. Make it again with [`reload.OnPatch`](what-patches-live.md#what-was-made-at-startup), or run `hgo restart`.
- **Did hgo print `saved, no function bodies changed`?** The edit compiled to the same code, for example a comment or an unused value.
- **Did another package of the same save fail to compile?** A save is applied whole or not at all. Fix the error and save again: the edits of the failed save are applied with the next one.
- **Did hgo say that closures keep their old code?** Closures that existed before the patch can't run code that captures other variables. See [Closures](what-patches-live.md#closures).
- **Is the file in a watched package?** hgo watches the packages of your module or workspace that the program imports. The `watching ... N packages` line says how many.
- **Is it not a Go file?** hgo restarts the program for files that a watched package embeds with `//go:embed`. It doesn't watch others, such as templates the program reads from disk: the program has to read them again itself. See [Embedded files](projects.md#embedded-files).
- **Is it a template, and hgo said `patched`?** With `-live-embeds`, a template that the program parsed when it started stays as it was. Parse it again with [`reload.OnEmbedChange`](projects.md#embedded-files-without-a-restart).
- **Is the program built by hgo?** A program started any other way isn't watched. Use `hgo run`, or `hgo patch`.

## `no hgo run is running`

`hgo restart` finds an `hgo run` of the same user, by its socket in a [private folder](cli.md#files). Where that is depends on `XDG_RUNTIME_DIR` and `TMPDIR`: they have to be the same in both terminals. For a program in a container, run `hgo restart` in the container.

## `program exited before the agent started`

The program exited (or crashed) before its agent began to listen, so there was nothing to patch. Its own output is above the message, and hgo exits with its exit code. Run it with `go run` to see the same failure without hgo.

## `program crashed`

The program panicked, or something else [ended it by force](cli.md#stopping-and-exit-codes). Its own output is above the message. Save a fix, and hgo builds the program and starts it again; its state is lost. hgo never starts it again by itself, and in a script it exits.

If hgo says `program exited: exit status 2` after a panic, and exits, it couldn't tell that this was a crash: the program sets its own output with `debug.SetCrashOutput`, or no one is at a terminal.

On Windows, `fatal error: exception dispatched below goroutine stack bottom` is [a bug in Go](https://go.dev/issue/81238), with or without hgo. If the processor has AMX, as recent Intel Xeons do, a nil dereference in a small goroutine ends the program even if the code recovers from it. Go 1.27.5 still has it. The nil dereference is in the goroutine that the message names.

## `waiting for the program's packages to initialize`

The agent starts with your program's packages, after the ones it depends on, and before `main`. If a package takes long to initialize (it connects to a database in a `var`, say), hgo waits as long as that takes. A save meanwhile starts the program over with the new code.

## `waiting for the debugger to continue the program`

A debugger has stopped the program, at a breakpoint for example, and the agent is part of the program. The save is patched as soon as the program goes on.

## `the program's agent did not answer`

hgo restarts a program that doesn't react to a patch for a minute. Without a debugger that means the whole process hangs: it is suspended (`kill -STOP`), or a goroutine keeps the runtime from stopping the others.

## `not patched: a debugger has a breakpoint at the start of ...`

Clear the breakpoint and save again. See [Debugging](debugging.md#save-while-debugging).

## `the agent could not start`

The agent could not open its socket; the message has the reason. The usual one is a very long temp directory: Unix sockets allow paths of about 100 characters. Set `TMPDIR` to a shorter one.

## `socket folder ...`

hgo refuses a socket folder that someone else owns, that is a symlink, or that other users can open. Remove the folder and run again.

## `HOTGRAFT=off disables the agent`

The variable is set in your environment. It is for programs that import the agent themselves; under `hgo run` there would be nothing to patch. Unset it.

## `the program file on disk is not the running program`

The agent reads the program's symbol table from its file when the first patch arrives. If that file was rebuilt or replaced since the program started, its addresses no longer match, and the agent refuses to patch and asks for a restart. `hgo run` keeps its binary in a private temporary folder, so this mostly happens with `hgo patch` and a program you rebuilt yourself, on macOS or Windows (on Linux the agent reads the running image through `/proc/self/exe`). Start the program again from the new build.

A similar message, `was the program linked with -s`, means the binary has no symbol table. Build it without `-s` (`hgo run` overrides `-s` for you).

## `hotgraft_supports_go1_X_to_go1_Y_only`

Your Go version is newer (or older) than this release of hotgraft supports. Each Go release changes the object format a little. Use a supported toolchain with `-go`, or update hotgraft. See [Go versions](../internals/go-versions.md).

## Builds fail with `could not import ... (object is [go object ... amd64 ...] expected [... arm64 ...])`

Versions up to 0.4.1 kept compiled packages in a cache of their own, which could go stale: after building for another `GOARCH`, or after a Go upgrade (`object is [go object ... go1.26 ...]`). Later versions have no such cache. Update hotgraft, or delete the `hotgraft` folder in your user cache directory (`~/Library/Caches/hotgraft` on macOS, `~/.cache/hotgraft` on Linux, `%LocalAppData%\hotgraft` on Windows).

## The program restarts on every save

Look at the lines under `restarting (state is lost)`; they say why. Common causes:

- `signature changed`: a parameter, result or receiver type changed, and something could still call the old version. If a function is `still running`, it has a loop that calls the changed one: move the body of the loop to a function of its own. If the changed function is used `as a value`, as handlers are, a small function around it that is the value instead lets it change. See [Signatures](what-patches-live.md#signatures). Changing a constant that the signature uses, as in `func sum(a [n]int)`, always restarts.
- `type changed`: a struct's fields changed, including their order, or an alias (`type A = B`) stands for another type. If a struct's fields changed, the program [had a value of the old type in use](what-patches-live.md#struct-fields), or might have had one: the rest of the line says which. It can [empty a cache itself](what-patches-live.md#emptying-a-cache) before the change.
- `types declared inside functions got other numbers`: an edit added, moved or removed a type inside a function, and types in functions after it count from there. See [Types inside functions](what-patches-live.md#types-inside-functions).
- `constants renumbered`: a new name in the middle of an `iota` block, or in front of a last one like `numStatus`, gives those after it other numbers than the program has stored. Add names at the end. See [Renumbered constants](what-patches-live.md#renumbered-constants).
- `initialization changed`: an `init` function or other initialization code changed. It only runs at startup. A closure created in `init` (a handler it registers) still patches live.
- `initial value changed`: a global's initial value changed, and the program can't get the new one: the program has changed the variable, startup used it, or it is computed and something else may have the old one. The rest of the line says which. [More](what-patches-live.md#new-initial-values) A map or a list that only functions of its package read, and that is not passed on, [can change](what-patches-live.md#computed-values).
- `global changed type`: a package-level variable has a new type.
- `function became a variable`, `variable became a function`: code in the program still uses the old one.
- `generic function uses its type parameters differently`: running callers pass it a table of the types it needs, and the new body needs more.
- `embedded file changed` (or `added`, `removed`): the program was built with other contents. If nobody saved that file, something else writes to it: a build tool that watches your frontend, or the program itself. A program that writes to a folder it embeds restarts every time, unless it does so [while it starts](projects.md#embedded-files); let it write somewhere else. For a program that can take new files while it runs, see [Embedded files without a restart](projects.md#embedded-files-without-a-restart).
- `assembly changed`: assembly is never patched.
- `dependency changed`, `go.mod changed`: a save needs a package that isn't the one the program was built with.
- `method set changed`: a type gained or lost a method that code looks for while the program runs, such as `String`, or any exported one if the program uses GORM, `net/rpc` or other code that looks methods up by name ([more](what-patches-live.md#methods-and-interfaces)). Editing the method's body afterwards patches live.
- `import removed`: a package that was imported as `_`, for what its `init` does, isn't any more.
- `new global set by init`: the initial value of a new global is computed, and hgo could not do that while the program runs, or it failed. The rest of the line, or another line, says why. [More](what-patches-live.md#new-globals-with-a-computed-value)
- `uses cgo with //export`: C can call the Go functions of the package at any time. Move them into a small package of their own.
- `C code changed`, `uses C code the program was linked without`: C code is never patched. Go code that uses it is ([more](projects.md#cgo)).
- `the program is too large to patch on arm64`: patched code can't be more than 128 MiB away from the program's own code there, and the program's code, embedded files and large variables take that much. From about 80 MiB of them this restart comes after some patches, and with 128 MiB or more it comes with every save. Embed large files only in release builds, with a build tag, and read them from disk while you develop. amd64 has no such limit in practice (2 GiB).
- `code pool full`: the pool for patched code is full after about 3,000 patches. The restart empties it.
- `the program replaced itself (exec)`: the program started itself again in the same process, which undoes the patches. hgo restarts it with the code on disk. A program that has no patches yet can do so without a restart.

If the build for a restart fails, hgo shows the error, the old program goes on, and your next save tries again. Until a build works no save is patched, since the restart is still due. See [Command reference](cli.md#output).

## cgo

`hgo` itself builds without cgo (`CGO_ENABLED=0 go install ...` works). The program it runs is a different matter on macOS: the agent writes code through the Mach VM API, which needs cgo, so the program must be built with cgo enabled and a C compiler (the Xcode command line tools). On Linux and Windows the agent needs no cgo; only cgo packages of your own need a C toolchain, as with `go build`.

## Stack traces show odd files or lines

Patched code is registered with the runtime, so panics, stack traces and profilers show the right function, file and line. Functions that didn't change keep the line numbers they were compiled with, so after an edit further up in the file they are off by the lines you added or removed ([why](what-patches-live.md#line-numbers)). If you see anything else, please [open an issue](https://github.com/hamdiwanis/hotgraft/issues) with the `hgo` output.

## Reporting a bug

The most useful report has:

1. the `hgo` output, ideally with `HOTGRAFT_VERBOSE=1`,
2. `hgo version`, `go version`, and your OS and CPU,
3. the smallest program and edit that show the problem.

[Open an issue](https://github.com/hamdiwanis/hotgraft/issues/new/choose).

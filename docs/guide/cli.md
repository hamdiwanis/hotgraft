# Command reference

## `hgo run`

```
hgo run [flags] PKG [ARGS...]
```

Builds `PKG` in dev mode, runs it with `ARGS`, and patches it on every save until you stop it. `PKG` is a directory (`.`, `./cmd/server`) or an import path (`example.com/app/cmd/server`) of a main package. Lists of `.go` files, which `go run` also accepts, are refused: hgo needs a package to watch.

| Flag | Default | Meaning |
|---|---|---|
| `-go CMD` | `go` | Go command to build and patch with. Use it to pick a toolchain, e.g. `-go go1.26.12`. |
| `-struct-fields` | `true` | Patch changed struct fields and tags without a restart, if the program has no value of the old type in use. See [Struct fields](what-patches-live.md#struct-fields). The program needs [more memory](what-patches-live.md#what-it-costs) for it: `-struct-fields=false` turns it off. |
| `-live-embeds` | | Put changed `//go:embed` files into the running program instead of restarting it. For programs that read them on each use: what the program made of them before, such as parsed templates, stays. See [Embedded files](projects.md#embedded-files-without-a-restart). |
| `-debug` | | Build the program and its patches without optimizations, so that a debugger finds every variable, and on Linux show patched functions to Delve ([Debugging](debugging.md)). `-gcflags='all=-N -l'` is the same. |
| `-poll DURATION` | `20ms` | How often to look for saved files. Must be greater than zero. In a large program hgo looks less often, to use at most 5% of one core. |
| `-on-patch CMD` | | Shell command to run after each save that is live. See [below](#on-patch). |
| `-json` | | Write [events](#json) to standard output, one JSON object per line. The program's standard output goes to standard error. |
| `-v` | | Also print per-package timings, new functions, packages loaded for a patch, and code pool use, and the packages that `go build -v` names. |
| `-tags`, `-ldflags`, `-mod`, ... | | The [flags of `go build`](#build-flags). |

### Build flags

`hgo run` takes the flags of `go build` and `go run`, and reads those in `GOFLAGS`, also if `go env -w` set it. The command line overrides `GOFLAGS`. Each flag has its usual effect, in the first build and in every patch after it, or hgo refuses it and says why. None is ignored.

| Flag | With hgo |
|---|---|
| `-C DIR` | hgo changes to `DIR` first; `PKG` and all paths are relative to it. Like `go`, hgo doesn't accept it in `GOFLAGS`. |
| `-tags`, `-trimpath`, `-installsuffix`, `-modcacherw`, `-pkgdir` | For the build and for patches. With `-trimpath`, patched functions have the short paths in stack traces too. |
| `-ldflags` | Added to hgo's own. Variables set with `-X` keep their value after a patch; a patch that is the first to use such a variable restarts. `-s` is overridden, with a warning: patching needs the symbol table. Only for the main package, so a pattern other than `all=` is refused. |
| `-mod`, `-modfile` | As for `go build`. With `-mod=mod`, a save that needs a module `go.mod` lacks adds it and restarts. |
| `-overlay` | hgo watches the files that the overlay puts in place, instead of those they replace. A change of the overlay file itself restarts. |
| `-o FILE` | Builds the program to `FILE`, or into the folder `FILE`, and leaves it there. It is the dev build, without the patches made since. After a restart it is the new program, which takes the place of the old one when that has stopped. |
| `-buildvcs`, `-v` | For the build. A patch leaves the program's build information as it is. |
| `-x` | Prints the commands of the build and of every patch. |
| `-work` | Prints the temporary folders of hgo and of the go command, and keeps them, with the objects of every patch. |
| `-p N` | Limits the build, and how many packages hgo compiles at once. |
| `-a` | Compiles everything anew, once: not again for each restart. |
| `-race`, `-msan`, `-asan`, `-cover`, `-covermode`, `-coverpkg` | Refused: patches would not be instrumented. Mixing instrumented code with plain code gives false reports. |
| `-gcflags` | `-gcflags='all=-N -l'`, which debuggers ask for, is the same as [`-debug`](debugging.md#debug): it holds for the whole program, also without `all=`. `-l` alone is what hgo does anyway. Others are refused: hgo has to choose the compiler's flags, the same for the program and every patch. |
| `-asmflags`, `-pgo` | Refused, except `-pgo=off`, which hgo uses anyway. |
| `-buildmode`, `-linkshared` | Refused, except for the default of the system: hgo can only patch a normal executable. |
| `-n`, `-exec`, `-toolexec`, `-compiler=gccgo`, `-gccgoflags` | Refused: they replace the build, the compiler or the way the program is started. |

Settings of the go command such as `GOEXPERIMENT`, `GOAMD64` and `GOARM64`, from the environment or `go env -w`, hold for patches too. The program and the command of `-on-patch` get your `GOFLAGS` as it is.

### Output

hgo writes its messages to standard error, so the program's standard output stays its own. Each message is one line, `hgo <mark> <text>`, with details indented under it. Names are shortened to the package name and symbol (`store.Name`, `main.(*Server).hello`).

```console
$ hgo run ./cmd/server
hgo › building ./cmd/server
hgo ● watching ./cmd/server · 3 packages · pid 4785
hgo ✓ patched store.Name · 31ms
hgo · saved, no function bodies changed
hgo ↻ restarting (state is lost)
      type changed: store.Pair
hgo › building ./cmd/server
hgo ● watching ./cmd/server · 3 packages · pid 4791
hgo ✗ compile error
      store/store.go:13:30: undefined: x2
```

| Mark | Meaning |
|---|---|
| `›` | Progress: building the program, or waiting for something. |
| `●` | The program is running and hgo watches its packages. |
| `✓` | A save is live: the functions patched and the variables that got an [initial value](what-patches-live.md#new-initial-values), a changed one or that of a new variable whose value is computed, the embedded files that are [in the program now](projects.md#embedded-files-without-a-restart), and the time from save to live code. |
| `·` | Nothing to do: the save changed nothing compiled (a comment, formatting) or left an embedded file as it was, the program exited cleanly, or hgo is waiting for the next save. |
| `↻` | Restarting, with the reasons under it. |
| `!` | A warning, or something to know about the last save; hgo carries on. |
| `✗` | An error. A compile error keeps the program running the last good code, and so does a debugger's breakpoint that is [in the way of a patch](debugging.md#save-while-debugging). |

Colors are used only when standard error is a terminal. `NO_COLOR` (any value) or `TERM=dumb` turns them off; `FORCE_COLOR` turns them on.

Restart reasons:

| Reason | Meaning |
|---|---|
| `signature changed: F, ...` | A function's or method's parameter, result or receiver types changed, and the rest of the line says how something could still call the old version. See [Signatures](what-patches-live.md#signatures). |
| `signature changed: F` | A constant in the signature changed (the `n` of `[n]int`). |
| `type changed: T` | A type's layout changed, or fields were reordered. A generic type counts if the program may have an instance of it, also if only a constant changed that is the length of an array in it. |
| `type changed: T, and ...`, `type changed: T, which ...` | Why this change of `T` could not be patched. See [Struct fields](what-patches-live.md#struct-fields). |
| `types declared inside functions got other numbers: T` | A type inside a function was added, moved or removed before these. See [Types inside functions](what-patches-live.md#types-inside-functions). |
| `constants renumbered: A was 1, which is B now` | A constant of an `iota` block, or of a type like `type Status int`, lost its value to another name, and the program may have stored it. See [Renumbered constants](what-patches-live.md#renumbered-constants). |
| `global changed type: V` | A package-level variable has another type. |
| `initial value changed: V` | A package-level variable's initial value changed, and the old or the new one is computed at startup. Other lines say what else changed about initialization, or `hgo patch` was used. |
| `initial value changed, and the program may have changed it since: V` | The value is computed, and it is not what it was when `main` began, or some code assigns to the variable or to a field in it. `(field F)` says which. See [Computed values](what-patches-live.md#computed-values). |
| `initial value changed, and other code may have a part of the old one: V` | The value has types (`reflect.Type`), which look the same wherever they come from. |
| `initial value changed, and the program has weak pointers, finalizers or cleanups, which may be for the old one: V` | Code calls `weak.Make`, `runtime.SetFinalizer` or `runtime.AddCleanup`. |
| `initial value changed, and a goroutine was started with the old one: V` | Code has `go V.run()` or the like. |
| `initial value changed, and X still has something of the old one: V` | hgo found a pointer into the old value in the program's memory. `X` is a variable, `a goroutine in F`, or `a value on the heap` with its type. See [Computed values](what-patches-live.md#computed-values). |
| `initial value changed, and there is no telling what still uses the old one: V` | That search could not follow the old value. The same goes for one that is `too large` for it. |
| `initial value changed, and code may compare errors with the old one: V` | The error is not declared directly with `errors.New` or `fmt.Errorf`, so it may be that of another variable. |
| `initial value changed, and it can hold anything: V` | The value has an interface, and its code makes templates with `html/template`, which change when they run. |
| `initial value changed, and computing the old one used F, which may have left something behind: V` | The code of the old value did more than make a value, or hgo can't tell. |
| `initial value changed, and computing the new one ...: V` | The code of the new value uses something that is not as it would be at startup, or it failed. |
| `initial value is computed from W, which changed, and ...: V` | The initial value of `V` would be another one too, and the rest says why it can't be computed again. |
| `initial value changed, but the program had changed the variable: V` | The variable, or something its value contains, is not as it was at startup any more. |
| `initial value changed, and ... may have used the old one: V` | An `init` function, or the initial value of another variable, may have used it. |
| `initial value changed, but F was using the variable all the time: V` | hgo found no moment in which it was safe to set it. |
| `initial value changed, and code has a pointer to an element: V` | A slice in it changed. Code with `&V[i]` could go on with an element of the old one. |
| `initial value got shorter, and code that is no longer in the source may still use it: V` | A function that was deleted, or a closure that keeps its old code, could go on with the old length. |
| `initial value got shorter, and code has a pointer to it: V` | Code may go on with the old length, and hgo can't tell where. See [New initial values](what-patches-live.md#new-initial-values). |
| `initialization changed: pkg.init` | An `init` function or other package initialization code changed, such as `var _ = register(...)`. |
| `function became a variable: F`, `variable became a function: V` | A name changed its kind. |
| `generic function uses its type parameters differently: F` | The new body needs types that running callers don't pass. |
| `embedded file changed: F`, `embedded file added: F`, `embedded file removed: F` | A file that a package embeds with `//go:embed` is not the one in the program. See [Embedded files](projects.md#embedded-files). |
| `a function registered with reload.OnEmbedChange returned false` | Or it `panicked`, or `took longer than 10s`. So the program can't go on with the new files. |
| `embedded file changed, but the program has changed the variable: V` | This and the following only with [`reload.OnEmbedChange` or `-live-embeds`](projects.md#embedded-files-without-a-restart). `V` doesn't have the old files, so hgo doesn't write the new ones over what it has. |
| `embedded file changed, but F was using the variable all the time: V` | hgo found no moment in which it was safe to change it. |
| `embedded file got shorter, and ...: V` | A `string` or a `[]byte` got shorter, and some code may go on with the old length: code that has a pointer to it, or that is no longer in the source. |
| `embedded files changed, and new code has to be initialized before: V` | The save also brings a new global or package with code that runs before the new files are in place. |
| `embed patterns changed: pkg` | The `//go:embed` lines changed together with a file. |
| `the program changed files that it embeds while it started: pkg` | hgo doesn't know which contents the program has. |
| `embedded files change all the time` | Something writes to them faster than hgo can compile. |
| `assembly changed: pkg` | A `.s` file changed. |
| `dependency changed: P` | A package outside your module isn't the one the program was built with any more, and the save needs it. |
| `go.mod changed` | The save imports something that `go.mod` gained since the program was built, or that `-mod=mod` added to it. |
| `overlay changed: F` | The file given with `-overlay` was edited. |
| `new variable with a value from -ldflags -X: V` | The save is the first to use a variable that `-X` sets. Only the linker can give it the value. |
| `method set changed: T ...` | A method makes the type implement an interface, or its removal ends that, or code can look it up by name. The line says which. See [Methods and interfaces](what-patches-live.md#methods-and-interfaces). |
| `promoted method changed: F, ...` | A type got a method of its own in place of one from an embedded field, or lost it, and something could still find the old one. Only with Go 1.28. See [Methods and interfaces](what-patches-live.md#methods-and-interfaces). |
| `import removed: P` | An `import _` is gone. What the `init` of the package did can't be undone. |
| `new global set by init: V` | A new global whose value is computed at startup, and something else about initialization changed in the same save (the other lines say what), or `hgo patch` was used. |
| `new global set by init, and it uses X, ...: V` | The code of its initial value uses something that is not as it would be at startup. See [New globals with a computed value](what-patches-live.md#new-globals-with-a-computed-value). |
| `new global set by init, which ...: V` | That code panicked, ended its goroutine or took longer than 10 seconds. |
| `... uses cgo with //export, which cannot be patched` | The package has `//export` functions, or it uses SWIG (`with SWIG`). See [cgo](projects.md#cgo). |
| `C code changed: pkg` | The comment above `import "C"`, a C file or a header changed. |
| `the program doesn't have the C code of pkg` | A package with cgo is new to the program. |
| `uses C code the program was linked without: C.f` | The save is the first to call the C function `f`, or the first to call it as `n, err := C.f()`. |
| `... code pool full ...` | The pool for patched code is full; a restart empties it. |
| `the program replaced itself (exec) ...` | The program called `exec` on itself, as some do to load their configuration again. It then runs the code it was built from, so hgo builds it anew. |
| `needs code the running program does not have: ...` | The patch uses code hgo couldn't find to load. |
| `the program has already made the type T with reflect` | The program built a type at run time (`reflect.SliceOf`, `reflect.New`, ...) that its code didn't have, and now the code has it. There would be two of it. |
| `asked for with hgo restart` | Somebody ran [`hgo restart`](#hgo-restart). |
| `uses a map the program was linked without: V` | A large global map that nothing used was dropped from the program with the code that fills it. Only in programs built without `hgo run`. |
| `uses a variable the program was linked without: V` | The save is the first to use a variable such as `var conf = &Config{Port: port()}`. Nothing used it, so it was dropped from the program, and the startup code that computes a part of it is over. |

The agent can also refuse a patch and ask for a restart, for example when the program file on disk is no longer the running program.

For a restart, hgo **builds first**. The old program runs until the new one is ready, so it is only gone for as long as it takes to stop one and start the other. If a file is saved during the build, hgo builds again. If the build fails, the old program goes on:

```console
hgo ↻ restarting (state is lost)
      C code changed: example.com/app/thumb
hgo › building ./cmd/server
# example.com/app/thumb
../../thumb/thumb.go:6:39: undefined: x2
hgo ✗ build failed: exit status 1
hgo · the old program goes on, waiting for the next save
```

The next save tries the restart again, with all that changed since, also if hgo could patch that save alone.

If the program **crashes**, hgo stays, and the next save builds the program and starts it again:

```console
panic: boom

goroutine 21 [running]:
main.handler.func1()
	/src/app/cmd/server/main.go:21 +0x25
created by main.handler in goroutine 20
	/src/app/cmd/server/main.go:21 +0x3e
hgo ✗ program crashed: panic: boom
hgo · waiting for the next save
```

[Stopping and exit codes](#stopping-and-exit-codes) says what counts as a crash, and when hgo ends instead.

### `-v`

With `-v`, each package a save compiles and patches adds a line under the save's result, and a save that adds functions names them:

```console
hgo ✓ patched store.Name · 31ms
      new: store.Extra
      store: compile 20ms, apply 14ms, total 15ms, code pool 16 KiB
```

| Part | Meaning |
|---|---|
| `compile` | Time to compile the package. `(after go list ...)` adds the time to ask the go command about the package, which is needed when its files or imports changed. |
| `apply` | Time the agent took to load the code and redirect the functions. |
| `total` | The agent's round trip, as hgo saw it. |
| `code pool` | Memory used so far for patched code (48 MiB available; each patch takes at least one page, usually 16 KiB). |
| `new:` | Functions that didn't exist before, loaded with the patch. |
| `loaded code from` | Packages the program had never linked, loaded for this patch. |

`HOTGRAFT_VERBOSE=1` does the same as `-v`, and also prints the agent's own steps for each patch.

### `-on-patch`

```sh
hgo run -on-patch 'curl -s --retry 10 --retry-delay 1 --retry-connrefused localhost:8080/health && ./refresh-browser' ./cmd/server
```

Runs a command when a save is live, to refresh a browser or run a test. It runs through `sh -c` (`cmd /c` on Windows), in the folder hgo was started in, once per save, however many packages the save changed. It doesn't run when the program first starts, for a save that changed nothing, or for one that doesn't compile or is [refused](debugging.md#save-while-debugging).

It also runs **after a restart**, since that makes a save live as well, and what has to be refreshed doesn't care how the new code got there. `HOTGRAFT_EVENT` tells the two apart. After a restart the new program may still be starting, so a command that needs its port has to wait for it, like the one above.

| Variable | Value |
|---|---|
| `HOTGRAFT_EVENT` | `patched` or `restarted` |
| `HOTGRAFT_PID` | The program's process id. |
| `HOTGRAFT_FUNCS` | The patched functions by full name (`main.render`, `example.com/app/store.(*DB).Get`), one per line. After a restart, those patched since, usually none. Longer than 16 KiB, it is cut and the last line is `...`. |
| `HOTGRAFT_VARS` | The variables that got an initial value (`main.limits`) or new [embedded files](projects.md#embedded-files-without-a-restart), likewise. |
| `HOTGRAFT_FILES` | Those files, as in hgo's messages (`web/index.html`), likewise. |

hgo doesn't wait for the command. If more is saved while it runs, it runs once more when it is done, for all of that together. If it fails, hgo prints a warning (`hgo ! -on-patch: exit status 1`) and carries on. What it prints goes to standard error. When hgo exits, it ends the command and whatever the command left in the background. That happens even if hgo is [killed itself](#stopping-and-exit-codes).

For code of the program itself that should run after a patch, there is [`reload.OnPatch`](what-patches-live.md#what-was-made-at-startup).

### `-json`

With `-json`, hgo writes what happens to standard output for editors and scripts, one JSON object per line. Its messages for people still go to standard error, unchanged. [Editors](editors.md) has an extension for VS Code, and what to look out for in one of your own.

The program shares hgo's terminal, and anything it prints, half a line for example, would break up events on the same stream. So with `-json` standard output is hgo's alone, and **the program's standard output goes to standard error**. If nobody reads the events any more, because the editor has crashed, hgo stops the program and exits: at once on Linux and macOS, with the next event on Windows.

```console
$ hgo run -json ./cmd/server 2>/dev/null
{"version":1,"time":"2026-12-25T09:30:00.120Z","event":"building","package":"./cmd/server","dir":"/src/app/cmd/server"}
{"version":1,"time":"2026-12-25T09:30:01.450Z","event":"watching","package":"./cmd/server","dir":"/src/app/cmd/server","pid":4785,"packages":3}
{"version":1,"time":"2026-12-25T09:30:20.031Z","event":"patched","functions":["example.com/app/store.Name"],"variables":[],"files":[],"duration_ms":31.204,"kept_closures":[],"startup_only":[]}
{"version":1,"time":"2026-12-25T09:30:31.877Z","event":"compile_error","errors":[{"file":"/src/app/store/store.go","line":13,"column":30,"message":"undefined: x2"}],"message":"store/store.go:13:30: undefined: x2"}
```

Every event has `version` (1), `time` (UTC) and `event`. The version changes if a field is removed or means something else. New events and fields can come without that, so ignore those you don't know.

| `event` | Fields | Meaning |
|---|---|---|
| `building` | `package`, `dir` | The program is being built, at the start or for a restart. The old one runs meanwhile. `package` is as in the messages, `dir` its folder. |
| `watching` | `package`, `dir`, `pid`, `packages` | The program runs with process id `pid`, and hgo watches that many packages. |
| `patched` | `functions`, `variables`, `files`, `duration_ms`, `kept_closures`, `startup_only` | A save is live. `functions` has all patched functions by full name (or, if there are none, the types that got other fields or tags), `variables` those that got an initial value or new embedded files, `files` [those files](projects.md#embedded-files-without-a-restart) as in the messages, `kept_closures` those whose existing closures [keep their old code](what-patches-live.md#closures), `startup_only` those that [only ran at startup](what-patches-live.md#what-was-made-at-startup), so that nothing calls the new code. |
| `still_running` | `functions` | About 2 seconds after `patched`: these functions [run on with their old code](what-patches-live.md#when-does-new-code-run), such as a loop in `main`. Those in `startup_only` are left out. The new code is used the next time they are called. It comes once for a patch, and not if something was saved meanwhile. |
| `unchanged` | | A save changed no function and no embedded file. |
| `compile_error` | `errors`, `message` | A save, or the build, has mistakes: a list of `file` (absolute path), `line`, `column` (in bytes from 1, or 0 if unknown) and `message`. The `message` outside the list is all the text. |
| `waiting_for_debugger` | | A save has to wait: a debugger holds the program, at a breakpoint for example. The save's result follows when the program goes on. |
| `refused` | `functions`, `message` | A save was not patched because a debugger has breakpoints where hgo has to write, at the start of these functions. The program goes on without it, and the next save tries again. |
| `error` | `message` | Something else went wrong. |
| `restarting` | `reasons` | A change needs a restart: the [reasons](#output) as in the messages. `building` and `watching` follow, or an error. If the build fails, the old program goes on, and the next save brings `restarting` again; `waiting` follows if no program runs. |
| `waiting` | | No program runs, since it could not be built or started, or crashed. The next save tries again. |
| `warning` | `message` | A warning; hgo carries on. |
| `crashed` | `message`, `signal` | The program [crashed](#stopping-and-exit-codes). `message` is what it said, without the goroutines, such as `panic: boom`. `signal` is there only if there was one: `SIGSEGV` for a nil dereference, except on Windows. `exited` follows. |
| `exited` | `code` | The program exited, other than for a restart; it can also do so while the next one is built. hgo exits with the same code, unless `waiting` follows or `crashed` came before it. |

After `compile_error`, `refused` and `error` the program keeps running the last good code, unless `waiting` follows or hgo exits.

### Stopping and exit codes

Ctrl-C stops the program and then hgo. In a terminal the program gets Ctrl-C directly, as it would under `go run`; hgo doesn't send it a second one. A `SIGTERM` sent to hgo is passed on to the program, and `SIGHUP` (the terminal was closed) ends it too, unless hgo was started with `nohup`. If the program hasn't exited after 5 seconds, or on a second Ctrl-C, hgo kills it.

If hgo itself is killed (`kill -9`), the program is asked to end too, and killed after 5 seconds. So is what `-on-patch` and `hgo test` started. [Platforms](../internals/platforms.md#if-hgo-is-killed) says how.

When the program ends by itself, hgo exits with its exit code, or 128 plus the signal number if a signal ended it, so scripts see what they would see without hgo. That goes for a program that ends while hgo builds the next one, too.

**A crash** is different if someone is there to save the fix: with `-json`, or if standard input or standard error is a terminal. Then hgo [waits for the next save](#output). Elsewhere, in CI for example, it exits with the code. What counts as a crash:

- a panic that nothing recovers, and a fatal error of the Go runtime, such as `concurrent map writes` or a stack overflow,
- `SIGSEGV`, `SIGBUS`, `SIGFPE`, `SIGILL`, `SIGABRT` and `SIGTRAP`, and unhandled exceptions on Windows.

`os.Exit` is none, whatever the code, and neither are signals that ask the program to end, such as `SIGTERM`, `SIGKILL` (also from the system, when memory runs out) or `SIGQUIT`. A panic gives exit status 2, and so do `os.Exit(2)` and a wrong flag. To tell them apart, the agent has the Go runtime write what it prints in a crash to a private file as well ([`debug.SetCrashOutput`](https://pkg.go.dev/runtime/debug#SetCrashOutput)). Where that isn't possible, hgo doesn't guess, and exits as for any other end: if the program sets a crash output of its own, or panics while its packages initialize, before the agent starts.

Errors of hgo's own (a bad flag, a failed first build) exit with 1. A program that exits before its agent starts ends hgo with its exit code:

```console
hgo ✗ program exited before the agent started (exit status 3)
```

## `hgo test`

```
hgo test [flags] [PKG] [flags] [-args ARGS...]
```

Runs the tests of `PKG`, or of the package in the current folder, and again after each save, in the same process. [Tests on save](hgo-test.md) says when that is faster than `go test`, and when a result can differ from it.

| Flag | Meaning |
|---|---|
| `-fresh` | Run `go test` itself after each save, with any of its flags and packages: slower, but nothing that an earlier run or the setup left behind can change a result. |
| `-run`, `-skip`, `-v`, `-json`, `-count`, `-short`, `-failfast`, `-timeout`, `-parallel`, `-cpu`, `-shuffle`, `-fullpath` | As for `go test`. `-timeout` holds for each run. `-json` writes the events of `go test -json`, not those of [`hgo run -json`](#json). |
| `-args ARGS...` | What follows is for the tests. |
| `-go`, `-poll`, `-debug`, `-struct-fields`, `-live-embeds` | As for [`hgo run`](#hgo-run). |
| `-tags`, `-ldflags`, `-mod`, ... | The [flags of `go build`](#build-flags), as for `hgo run`, except `-overlay`, which is refused. |
| `-bench`, `-cpuprofile` and other profiles, `-coverprofile`, `-fuzz`, `-vet`, `-c`, `-list`, `-artifacts` | Refused, with the reason. They work with `-fresh`. |

Flags in `GOFLAGS` count too, as for `go test`.

The tests run in the folder of their package. Their output, and the lines `ok` and `FAIL`, go to standard output as `go test` would write them. hgo's own messages go to standard error, [as above](#output), with these additions:

| Message | Meaning |
|---|---|
| `runs only once: F, for G` | A restart: `F` ran before the tests, called by `G`, so a patch of it would have no effect on them. |
| `TestMain is new, or gone` | A restart, for the same reason. |
| `this run starts with what earlier ones left in V` | The tests changed the package-level variable `V`. Shown once for each variable. |
| `F may have run before the tests, and what it did then stays` | `F` was patched, but `TestMain` or the package's initialization can have called it through a function value or an interface. Shown once for each function. |
| `ending the tests, which still run the code from before the save` | A run went on for 5 seconds after a save. |

Ctrl-C ends hgo with the result of the last run: 0 if the tests passed and 1 if not, or if a run was going on. Between two runs, `TestMain` goes on after `m.Run` first, so that it can clean up. It has 30 seconds for that, or until a second Ctrl-C. A save that doesn't compile is not a run.

[`hgo restart`](#hgo-restart) works for `hgo test` too: the setup and the tests run again in a new process. During a run it waits for the end of it.

## `hgo patch`

```
hgo patch -pid PID [-funcs FUNCS] [-go CMD] [-debug] [-v] PKG
```

Patches a running program once. The program must import `github.com/hamdiwanis/hotgraft/agent` and be built with `-gcflags=all=-l -ldflags=-checklinkname=0`, by the same toolchain. `PKG` is the directory of the package to compile.

A patch can't be the first code to use a large global map in a program built this way: the linker dropped the map, and hgo patch says so. `hgo run` builds its programs so that they keep such maps. It also adds `-d=zerocopy=0` to the `-gcflags`: without that, a function that a patch makes write to a `[]byte` can get the bytes of a string.

Unless `PKG` is the main package, hgo patch doesn't know what else is in the program. It refuses to add or remove an exported method of a type whose [methods can be looked for](what-patches-live.md#methods-and-interfaces), and a function that now [keeps a pointer](what-patches-live.md#pointers-to-the-stack) it only looked at before, since the callers would have to be patched with it. It takes any generic type of the package for one that the program uses, so it refuses to change its fields. With `-funcs` it checks none of this.

| Flag | Meaning |
|---|---|
| `-pid PID` | Process to patch. |
| `-funcs LIST` | Comma-separated functions to patch, by full symbol name, e.g. `main.render,main.(*Server).hello`. |
| `-go CMD` | Go command; must be the toolchain the program was built with. |
| `-debug` | The program was built with `-gcflags='all=-N -l'`: compile the patch like that too. |
| `-v` | Print timings and the packages loaded for the patch. |

The build flags in `GOFLAGS` have to be those that the program was built with: hgo patch compiles the package with them, and refuses the ones that [`hgo run` refuses](#build-flags).

A program that uses [`reload.OnPatch`](what-patches-live.md#what-was-made-at-startup) is told about these patches too.

Without `-funcs`, hgo patch finds the changed functions, and variables with another initial value, by comparing with the object it last patched into that process, which it keeps in its cache folder. It sets variables of the main package only, since it does not know which other packages use one, and no new ones whose value is computed. The first `hgo patch` into a process therefore needs `-funcs`, and so does the first one after the program replaced itself with `exec`. Without `-funcs`, it refuses a [changed signature](what-patches-live.md#signatures), also if all callers were updated: it doesn't know all the code that the program ran before.

## `hgo restart`

```
hgo restart [DIR|PID]
```

Makes an `hgo run` in another terminal build its program and start it again, for example to run `main` again after an edit in it, or to begin with fresh state:

```console
$ hgo restart
hgo › restarting .
hgo ● restarted . · pid 4803
```

`DIR` is the folder of the program, or one above it if hgo runs only one program below that. The default is the current folder. `PID` is the process id of the program, as in the `watching` line, or of its `hgo run`. If it isn't clear which one you mean, hgo restart restarts none and lists what you can say:

```console
$ hgo restart
hgo ✗ more than one hgo run for ., say which:
      hgo restart 4785     ./cmd/server
      hgo restart 4911     ./cmd/worker
```

It is a restart like any other: the old program runs until the new one is built, and goes on if that fails. After a crash or a failed build, when hgo waits for the next save, it tries again at once. If hgo is patching, the restart comes after that. If hgo is building already, that build is the restart you asked for.

hgo restart returns when the new program runs. Its exit code is 1 if there is none; the errors are where `hgo run` is.

There is no key for it in the terminal of `hgo run`: what you type there goes to your program.

## `hgo version`

Prints the version of `hgo`.

## Environment variables

| Variable | Read by | Effect |
|---|---|---|
| `HOTGRAFT=off` | agent | The agent doesn't start. The program runs normally and can't be patched. |
| `HOTGRAFT_VERBOSE=1` | hgo | Same as `-v`, plus the agent's step-by-step timings for each patch. |
| `HOTGRAFT_DEBUG=1` | agent | Adds every loaded symbol to the agent's steps (shown with `HOTGRAFT_VERBOSE=1`). |
| `HOTGRAFT_DEBUG_MMAP=1` | agent | Prints each address the loader tries when it maps memory near the program, on the program's standard error. |
| `HOTGRAFT_NO_INIT=1` | agent | Restart instead of running the `init` code of packages a patch brings in. |
| `HOTGRAFT_POOL_LIMIT=N` | agent | Use only `N` bytes of the code pool (for testing what happens when it fills). |
| `HOTGRAFT_EVENT`, `HOTGRAFT_PID`, `HOTGRAFT_FUNCS` | the command of `-on-patch` | Set by hgo: [what was saved](#on-patch). |
| `NO_COLOR`, `FORCE_COLOR` | hgo | Turn colored output off or on. |
| `XDG_RUNTIME_DIR` | both | When set, the sockets of the agent and of `hgo run` live in `$XDG_RUNTIME_DIR/hotgraft`; if it isn't, or names a folder that doesn't exist or isn't yours, in `hotgraft-<uid>` under the temp directory (`%TEMP%\hotgraft` on Windows). |

## Files

| Path | Contents |
|---|---|
| User cache dir`/hotgraft/` | Extracted agent source, per-program build settings, `hgo patch`'s last objects, and for `hgo test` links to Go toolchains that are in the module cache. Safe to delete. Where there is no user cache directory, `hotgraft-cache-<uid>` in the temp directory. |
| `hotgraft-*` in the temp directory | One per `hgo run` or `hgo patch`: the dev binary, the objects of the running code and of each patch. Removed when hgo exits, unless it runs with `-work`. |
| `$XDG_RUNTIME_DIR/hotgraft/`, `$TMPDIR/hotgraft-<uid>/` or `%TEMP%\hotgraft\` | One socket per running program, `<pid>.sock`; for each `hgo run` one for `hgo restart`, `<pid of hgo>.run`, and one file for what the program says if it crashes, `<pid of hgo>.crash`. Private to you. Removed when the program or hgo exits; `hgo run` also removes what killed programs left. |

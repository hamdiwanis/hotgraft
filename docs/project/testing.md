# Testing

hotgraft is tested the way it's used: real programs, run under `hgo`, edited while they run, and checked from the outside.

## Running the tests

```sh
go test ./cmd/hgo ./internal/archives ./internal/build ./internal/debuginfo ./internal/diff ./internal/goloader/link ./internal/goloader/mmap ./internal/goloader/obj ./internal/onpatch ./internal/proto ./internal/release ./reload ./e2e/gotest ./e2e/replay    # unit tests
go test -gcflags=all=-l "-ldflags=-checklinkname=0 -s=false" ./agent ./internal/heap ./internal/trampoline
go test -timeout 60m -tags e2e -v ./e2e                                # end to end
GO=go1.26.12 go test -timeout 60m -tags e2e -v ./e2e                   # with another toolchain
```

The end-to-end suite builds `hgo`, starts each program under it, applies edits to the source, waits for hgo's verdict, checks the result over HTTP or the program's output, and reverts.

The unit tests cover the diff's rules (restart warnings, initial values, what startup may use, new variables whose value is computed and what that may use, matching closures, generic instances and their dictionaries, what generic functions do with their parameters (compared with what the compiler says about functions that aren't generic), declarations that are deleted and come back, dotted package paths, signatures, what can still call a function whose signature changed, what only startup calls, renumbered constants, package APIs), the compile step (symbol-to-package names such as `type:*strings.Builder`, importcfg overrides, when to ask `go list` again, where compile errors are), the list of compiled packages (compared with what a real link reads), the socket folder, that package `reload` brings nothing of the agent into a program, and `hgo`'s own parts (the watcher, which packages compile at the same time and what a save meanwhile stops, embedded files, vendor folders and workspaces, the unpacked agent source, stopping programs, messages, the events of `-json`, and the command of `-on-patch`: runs that would overlap, and that nothing of it is left running, and what ends the processes if hgo is killed), which program `hgo restart` means, the flags of `go build` (that each one the go command knows works or is refused, from the command line and from `GOFLAGS`, and what an overlay changes), and what makes the files of a release (archives, checksums, release notes, and that the SBOM and the archives have the licence of everything copied into the repository).

Three packages patch the test binary itself. `agent` compiles edited copies of `internal/testprog` and loads them: type switches, jump tables, generics, `defer` and `recover`, a nil dereference, stack growth, closures that exist already, packages the binary never had, patches of several packages that use what is new in each other, or of which only the last one fails, requests that fail, new initial values for variables of all kinds (`TestValuesTorn` sets a string and a slice hundreds of times while goroutines read them and the GC runs, `TestValuesAtOnce` checks that they change in one moment with the code, `TestValuesReplaced` that no call of a function whose signature changed sees them), variables that the program changed, new ones with computed values, also if that fails, the functions registered with `reload.OnPatch`, also ones that panic, functions that get another signature while they are called, a function that is called without a pause and patched again and again (`TestApplyBusy`), and that a patch stops the program once however many came before it. In `internal/trampoline`, `TestRedirectLeafUnderLoad` redirects and restores a frameless leaf function 2,000 times while goroutines call it in a loop, `TestRedirectBusy` does so with functions that use different arguments, also with nothing but other code right behind them, `TestMakeThunk` follows the changed stack check of every function in the test program, `TestRedirectLoopAtStart` redirects one while a goroutine is in its loop, `TestRedirectAll` checks that a set of redirects is made whole or not at all, and in one stop, `TestValues` where a goroutine may stop while a variable is written, `TestWaitLeft` that a goroutine is found wherever it is in a function, also before it has run, `TestIn` the same for several functions in one look, `TestRedirectAllLeft` that no goroutine in one of the given functions sees a redirect, and `TestValuesLeft` that none sees a new value. `TestRedirectBreakpoint`, `TestRedirectAllBreakpoint`, `TestRedirectBehindFrame` and `TestRedirectHidden` write breakpoints the way a debugger does, before, during and after a redirect, and `TestHide` looks at the jump of every small function in the test program, whether a breakpoint could change it. `internal/heap` finds values of a type in every kind of block, and nothing once they are gone, nor what hotgraft itself keeps while it changes a type (`TestUnprotect`). `TestHolders` and `TestHoldersGoroutine` in `agent` look for what has a value of a variable, or a part of it: other variables, blocks of the heap, the image, and goroutines in all places, and nobody once they have let go of it. `TestHoldersStart` compares values with what they were, after each kind of change, and `TestHoldersNew` looks at functions that the new value has too.

`internal/debuginfo` (tested on Linux only) makes debug information for a small program with the packages at the addresses the linker gave them, and compares it with the linker's: every line, variable, location, type and frame, for DWARF 5 and 4, with and without optimizations, and for arm64. Then it follows edits: what a debugger finds at each function, going by all files it has read, has to be what a fresh build of the same source says. `TestMoved` does 40 saves with a debugger attached, and `TestDamaged` reads hundreds of damaged objects. `GO=/path/to/go` picks the release that builds the program, which can be another one than that of the test, as with hgo.

The VS Code extension has tests of its own in `editors/vscode/tests` (`node --test`). A small module stands in for VS Code. They cut the events at every byte, send events and versions that the extension doesn't know, and start, patch, break, restart and stop a program with a real `hgo`, also with an editor that is killed. No process may be left.

## The suite

| Test | What it checks |
|---|---|
| `TestSoak` | 20,000 redirects of a function while 8 goroutines call it and the GC runs in a loop (`GOGC=10`). |
| `TestGraft` | 40 consecutive patches of a hot function under the same load. Every variant must print correct values. |
| `TestServer` | 24 typical edits to `examples/server`: handlers, closures, generics, subpackages, new imports, new globals, type changes, compile errors. After each one a visit counter must have kept its value. |
| `TestNewGlobal` | A global added by a patch keeps its value through later patches. |
| `TestValues`, `TestValuesPackages` | New initial values: numbers, strings, tables of structs with functions, pointers and interfaces, longer and shorter, together with functions, and in a package that others use. |
| `TestValuesPointer` | An object that a variable points to changes for code that copied the pointer, too. |
| `TestValuesRestart` | Initial values that can't be set, with the reason: changed by the program, used at startup (directly, through a function value or a method), with a pointer to an element of a slice, or shorter while in use or with a pointer to the variable. |
| `TestValuesOldCode`, `TestValuesLinked`, `TestValuesDebug` | An initial value changes together with a signature, with a function that begins to keep a pointer, or with the removal of code that used it. One that `-ldflags -X` sets stays. With `-debug`, patches that have data only work too. |
| `TestInits`, `TestInitsPackages`, `TestInitsFiles` | New globals whose value is computed: library calls, own functions, several that use each other, `var a, b = f()`, small and large maps, closures that later saves change, in several packages, and next to embedded files, build tags and assembly. |
| `TestAgain`, `TestAgainPackages`, `TestAgainOther` | Computed initial values that change: strings, regular expressions, templates, small and large maps, tables of structs and of functions, several from one call, those that others are computed from, also in two packages, from laid out to computed and back. Values that are gone, moved or in another order. |
| `TestAgainErrors` | An error variable with another text is still the same error for code that got it before. |
| `TestAgainRestarts` | Computed values that restart, with the reason: changed or kept by other code, used at startup, or made by code that may have left something behind. |
| `TestAgainHeld` | Values that something still has, or a part of them: a closure, a copied row or struct, a function in one, an iterator, a goroutine. |
| `TestAgainBusy` | Such values are set while goroutines read them and the garbage collector runs. |
| `TestInitsCaller` | The names of the source files in what such a patch loads are those of a normal build. |
| `TestInitsFlags`, `TestInitsSignatures`, `TestInitsTests` | The same with `-trimpath`, `-overlay`, `-ldflags -X` and `-debug`, together with a changed signature, and under `hgo test`. |
| `TestInitsRestart`, `TestInitsFail` | New globals that restart, with the reason: they use what the program changes or what the save changes, define a flag, come with changes to an `init` function, panic or block. |
| `TestWorkspace` | A `go.work` workspace of two modules: edits in both patch, and neither `go.work` nor `go.mod` changes. |
| `TestBuildFlags` | `-tags` selects the right files and an `-ldflags -X` value survives patches. |
| `TestGoflags` | The same for `-tags` in `GOFLAGS`, next to `-trimpath`, `-mod` and `-buildvcs`. |
| `TestFlagTrimpath`, `TestFlagLdflags`, `TestFlagMod`, `TestFlagModfile`, `TestFlagOverlay`, `TestFlagA` | One flag of `go build` each, on the command line and in `GOFLAGS`: its effect in the first build, after a patch, and after a restart it asks for. `-mod`, `-modfile` and `-overlay` also with a `go 1.21` module, which hgo builds in another way. |
| `TestFlagDebug` | `-debug`, and `-gcflags='-N -l'` on the command line and in `GOFLAGS`: the program and its patches are compiled without optimizations. |
| `TestFlagsOfOutput` | `-C`, `-o`, `-work`, `-x`, `-p`, `-buildvcs`, `-installsuffix` and `-pkgdir`, and that the program sees the user's `GOFLAGS`. |
| `TestGoSettings` | `GOEXPERIMENT`, `GOAMD64` or `GOARM64` and `GOFLAGS`, set with `go env -w`, hold for patches, in Go code and in assembly. |
| `TestFlagsRefused` | Every flag that hgo refuses, on the command line and in `GOFLAGS`, with its message. |
| `TestContainer` | The command the docs give for [containers](../guide/projects.md#containers), in Docker: the source is edited outside, and patched inside. It needs `HOTGRAFT_E2E_DOCKER`. |
| `TestCgo` | Go code of a cgo package patches. Changed C code, a C function that is new to the program, and a package with `//export` restart. |
| `TestRace` | `-race` is refused with an explanation, also in `GOFLAGS`. |
| `TestPackages` | A program of several packages: a package path with a dot, a constant used by another package, a new function called from another package and then edited again, a save that breaks one package (nothing applies until it is fixed, then both edits do), a function whose signature changes with its caller in another package, and restarts for a field swap and an `init` change. |
| `TestSignatures` | Functions and methods get other parameters and results, are changed back, removed and put back, with all callers updated: each save patches live. |
| `TestSignatureRestarts` | Each way in which something could still call the old version restarts and says so: a running loop, function values, handlers, interfaces, lookups by name, startup code, generics. |
| `TestSignatureBusy` | A signature that changes back and forth under load: no answer is missing or mixes two versions. |
| `TestSignaturePackages` | Two signatures change in one save, with callers in other packages, under load. So does that of a method that a type of another package has by embedding. A loop in another package restarts. |
| `TestTemplateMethods` | Methods that only a template uses are added, changed, get another signature, are replaced by one of the type's own, removed and put back, also in a type of another package that is embedded: each save patches live, and so does all of that after a restart. `String` restarts. |
| `TestTemplateRestarts` | A method for a template restarts if something else could look for it: a lookup that remembers the answer, one by number, a loop over the methods, one with a fixed name. So does the first template after the method came, and another signature while a template is in the method. |
| `TestTemplateInit` | A method for a template comes together with a new error, and with a variable whose value a template makes, which restarts. After a save that brought a package, one that only adds a method is a patch. |
| `TestTemplateStructFields` | A type gets or loses a field and a method for a template in one save, with methods from earlier saves. |
| `TestManyPackages` | A constant that 20 packages use changes five times, while clients send requests and goroutines call all 20 in a loop: none gets old code after new. |
| `TestOneOfTwo` | Saves of three packages of which one doesn't compile change nothing until it does. |
| `TestSaveWhileCompiling` | Two packages are saved while an older version of one compiles: the program gets both or none, and hgo reports no mistake that was put right meanwhile. A version that is only there while the compiler runs never gets into the program. A program that writes source files all the time doesn't keep others from being patched. |
| `TestOldGoLine` | A `go 1.21` module keeps one loop variable per loop, before and after a patch. |
| `TestClosures` | Closures made at startup run their new code, also after others were put before them or removed, or keep the old if they capture other variables. |
| `TestUnusedClosures` | A closure is removed from a function that nothing calls, so that the others get other names. Later saves patch, also one that begins to use it. |
| `TestRenumberedConstants` | A new name in the middle of an `iota` block restarts, and so does removing one there or putting one back with another number. What the program stores keeps its name. One at the end patches live. |
| `TestGenerics` | A generic function used by another package patches there; one that needs to know more about its type parameters restarts. |
| `TestGenericTypes` | Generic types whose layout changes while other packages have values of them, directly, in other generic types, or from before the type was deleted and put back: each restarts. One that nothing uses can change. |
| `TestLargeMap` | A change in a large map literal, which a function of its own fills. |
| `TestLeftOutVar` | The first use of a variable that the linker left out patches, and restarts if startup code computes a part of what it points to. |
| `TestMemProfile` | The first use of the memory profile, which the linker turns off in a program without one. |
| `TestPlugin` | A program that imports package `plugin`, in which the linker gives functions a second name and shortens those of types. |
| `TestLinkname`, `TestLinknameInit` | The first use of functions that the runtime has under the name of another package, such as `signal.Notify`, and that the `init` of such a package runs. |
| `TestComeBack` | Functions, variables and types that are deleted by one save and come back changed with a later one. |
| `TestEscape`, `TestEscapePackages` | A function that begins to keep a pointer restarts if a loop that runs its old code, of the last version or an earlier one, would go on passing it a variable on its stack. It patches live if the callers return, also those in another package and one that is running most of the time, and so does keeping a copy. What was kept is checked after each step. |
| `TestEscapeGeneric` | The same for generic functions and a method of a generic type in another package, called by a loop and by a closure from before a patch: calling the function that one is passed, using its results and keeping a copy patch live, and keeping a parameter restarts. |
| `TestStringBytes` | A function that begins to write to a `[]byte` made of a constant string patches live, and the string stays as it was. |
| `TestNewPackage` | A package first imported by a patch is watched, also if it did not compile at first. |
| `TestRemovedPackage` | A package that is deleted together with its last import is no longer part of the program: nothing in its folder is reported until something imports it again. Deleted without the import, it is an error until the import goes too. |
| `TestSlowStart` | A program that takes 7 seconds to initialize is waited for, and a save meanwhile isn't lost. |
| `TestRestartBuild` | The old program answers, from its own file, while the next one is built, and goes on if that fails, without getting patches. What was saved since is all in the next one. If it exits by itself meanwhile, hgo does too. Also with `-o`. |
| `TestRestartSaving` | A program that keeps writing to a folder it embeds doesn't keep hgo building for good. |
| `TestRestartCommand`, `TestRestartUnseen` | `hgo restart` from the program's folder and by process id, after a crash and after a build that failed. One build is enough if it is asked for during one, or right after a save. |
| `TestStillRunning` | A loop whose own code changed is named once, 2 seconds after the patch, and so is `main`. What the loop calls, a handler that is called without a pause, a function that somebody called again, and a patch with another save after it are not. |
| `TestStartupOnly` | A function that only `main` or an initial value called is named with the patch, and so is one that `main` is in; `still_running` doesn't repeat it. Handlers, also one that is a closure in such a function, what a function registered with `reload.OnPatch` calls, and what a loop or a goroutine calls are not. |
| `TestCrash`, `TestCrashWriting`, `TestCrashUnknown` | After a panic or a nil dereference hgo waits, and the next save starts the program, also after an `exec`. What the program wrote to a file it embeds before it crashed starts nothing, however soon it crashes; Go code saved just before does. A crash during the build for a restart doesn't stop that. `os.Exit(2)`, a crash output of the program's own, and a crash without `-json` and a terminal end hgo. |
| `TestLinkedFolder` | A program in a folder known by a symbolic link. |
| `TestVendor` | A program with a `vendor` folder, whose dependency exists nowhere else. |
| `TestDependency` | A dependency edited in place is never mixed into a patch. |
| `TestEmbed` | Embedded files of two packages, among 3,000 others: changed, added and removed files restart with the file's name, also when Go code is saved with them; the same contents, files that aren't embedded and temporary files don't; a restart that would not build doesn't happen. |
| `TestEmbedDuringBuild` | Embedded files saved while the program is built, or missing for a build. |
| `TestEmbedOwn` | A program that writes to a file it embeds while it starts is built once for each save, also if it exits before its agent starts. |
| `TestEmbedNewPackage` | Files embedded by a package that a patch brings in, also one written after the code. |
| `TestEmbedLive` | With `reload.OnEmbedChange`, files of two packages change, are added and removed, alone and with Go code, in an `embed.FS`, a `string` and a `[]byte`. It restarts with the reasons of both if the code can't be patched, if the function returns false or panics, if the program set the variable, and if the `//go:embed` lines changed too. |
| `TestEmbedLiveNew` | The same for a package and a variable that a patch brought. A later restart has the same files. |
| `TestEmbedLiveFlag` | `-live-embeds` for a program that says nothing: hgo tells once what stays as it was, and `-json` has the files. |
| `TestEmbedLiveBusy` | Files change 20 times while requests read them all the time. Each finds whole files. |
| `TestEmbedLiveCgo` | A package with cgo gets new files, and one with `//export` restarts. |
| `TestEmbedLiveSaving` | A program that writes to a file it embeds all the time restarts, once. |
| `TestEditorFiles` | Lock files and drafts next to the source change nothing. |
| `TestBusy` | A function that goroutines call without a pause patches at once, and never loses an argument. |
| `TestRecover` | Panics recovered in patched functions, with each kind of `defer`. |
| `TestNoFiles` | A save while the program is out of file descriptors patches once it has some again. |
| `TestExec` | A program that replaces itself with `exec` after a patch is restarted with the code on disk; before the first patch it carries on. |
| `TestDebugger` | Saves, breakpoints and detaching with Delve attached, with the events of `-json`, and that the `-on-patch` command runs only for what is live. Needs `dlv` in the `PATH`, and is skipped without it. CI has it, and the next four, on Linux amd64 with Go 1.27. |
| `TestDebugSmall` | Delve sets breakpoints in small functions that were patched before, on every instruction where the jump to the new code is now. The program goes on without a mistake, also when they are patched again and when the breakpoints are cleared. |
| `TestDebugPatched` | Delve in patched functions of a static and a dynamically linked program: breakpoints, `step`, `next`, `stepOut`, parameters, locals of a new type and stacks, patched before it attaches, while it is attached, twice, and after it detached. Needs `dlv` too. |
| `TestDebugRestart` | With `-debug`, the build for a restart fails. Delve still finds the patched code of the program that goes on, and then that of the next one. Needs `dlv` too. |
| `TestDebugAgain` | With `-debug` on Linux, a program that starts again from the same source as before still has debug information for its patches. |
| `TestKilled` | If hgo is killed, the program is asked to end, and so do the `-on-patch` command and the tests of `hgo test`, between runs, during one and with `-fresh`. The next hgo gets the port. |
| `TestHangup`, `TestOff` | Closing the terminal ends the program; `HOTGRAFT=off` is refused. |
| `TestStructFields` | Fields and tags of a type change seven times in a program that encodes, sorts and embeds its values: each save patches. With `-struct-fields=false` the first one restarts. |
| `TestStructFieldsRestart`, `TestStructFieldsEarlier` | Each place where an old value, or what is known about its fields, can be restarts and says so: the heap, maps, channels, closures, generic code, stacks, variables, constants, caches, old code of an earlier patch, `init`. Also together with a changed signature. |
| `TestStructFieldsLibraries` | Fields change in a type that `encoding/gob`, `yaml.v3`, `validator`, `gin`, `sqlx`, `gorm`, `pgx`, `gorilla/schema`, `goccy/go-json` or `json-iterator` has noted something about, three times each: each save patches. A gob connection that is in use goes on. |
| `TestStructFieldsGeneric`, `TestStructFieldsGenericType` | The same for a type that generic functions and types, iterators and `iter.Pull` use, and for a type that is generic itself. |
| `TestStructFieldsOnly` | The same for types with nothing but a string or a slice in them. |
| `TestBeforeTypeChange` | A program empties its own caches with `reload.BeforeTypeChange` and is patched. The function may panic. If it is removed, or doesn't return, the program restarts. |
| `TestKeepValues` | The recipe of the guide: a cache with 1,000 values is written down before the change of its type and read after, in the same process. |
| `TestStructFieldsInit`, `TestStructFieldsNewVariable` | Fields change in a save that also brings a new error, a package with one, or a variable of the type: it patches, and the garbage collector knows the new fields. If the code that runs first could have to do with the type, it restarts. |
| `TestStructFieldsBusy`, `TestStructFieldsTests` | Fields change under load, where no answer may mix two versions, and under `hgo test`. |
| `TestOnPatch` | The `-on-patch` command runs once for a save of two packages, once more for all that is patched while it runs, and after a restart. It may fail, and doesn't outlive hgo. |
| `TestReload` | A function registered with `reload.OnPatch` makes a page again after a patch, runs its own new body, may panic, and may be registered by a patch. The program requires hotgraft's module: from a proxy, vendored, replaced, and next to it in a workspace. |
| `TestJSON`, `TestJSONEmbed` | The events of `-json`, while the program prints lines like them, and for embedded files. hgo stops as soon as nobody reads them. |
| `TestHgoTest` | `hgo test`: an edited function, edited, new and removed tests, a failure that is fixed, compile errors, a panic, and restarts, with what `TestMain` set up kept or made anew. |
| `TestHgoTestOutput`, `TestHgoTestExit` | The output is that of `go test` but for the times, with `-v`, `-json` and others, and so are the exit codes, also after Ctrl-C during and between runs. |
| `TestHgoTestOnce` | A change in something that ran before the tests restarts, whatever called it: `TestMain`, `init`, `sync.Once`, a variable's value. |
| `TestHgoTestState` | Variables that the tests changed, and functions that the setup may have called, are named; with `-fresh` each run has a new process. |
| `TestHgoTestValues` | A new initial value of a variable, also of a table of test cases, is there for the next run. It restarts if `TestMain` used the old one or a test changed the variable. |
| `TestHgoTestFresh` | `-fresh` with several packages, `-cover`, an embedded file, a compile error, a test that hangs, and a wrong flag. |
| `TestHgoTestStuck` | A save ends a run that would not end by itself, and `hgo restart` starts the tests again. |
| `TestHgoTestOnPatch` | The tests wait for the functions registered with `reload.OnPatch`. |
| `TestHgoTestProcess` | What a test can see of its process is as under `go test`: folder, environment, arguments, goroutines, stacks. |
| `TestHgoTestRemovedPackage` | A package that only the tests import is deleted together with the import. |
| `TestHgoTestMainPackage`, `TestHgoTestModules`, `TestHgoTestEmbed`, `TestHgoTestEmbedLive` | Tests of a main package, with build flags in a module with an old go line and in a workspace, and with embedded files, also with `-live-embeds`. |
| `TestHgoTestRefused` | Flags of `go test` and packages that `hgo test` refuses, with the messages. |
| `TestAssembly` | A function that calls an assembly function patches. |
| `TestEarlyExit` | A program that exits before its agent starts ends hgo with the program's exit code. |
| `TestStripped` | `-ldflags "-s -w"` still leaves a program hgo can patch. |
| `TestNothingFreeNearby` | A program that leaves no free memory within reach of its code: new data goes into the code pool, and it patches. Linux only. |
| `TestFarPool` | A program with 160 MiB of variables between its code and the code pool: it patches on amd64, and restarts with the reason on arm64, whose branches reach 128 MiB. |
| `TestPoolFull` | A full code pool restarts the program, and patching continues. |
| `TestGoHTTPBin`, `TestGlance` | Edits to two open-source programs, cloned unmodified at pinned commits. |

Settings: `HOTGRAFT_FLIPS` (soak length), `HOTGRAFT_ROUNDS`, `HOTGRAFT_DURATION`, `HOTGRAFT_WORKERS` and `HOTGRAFT_GC=0` (graft test), `HOTGRAFT_E2E_FLAGS` (more flags for `hgo run`, e.g. `-debug`), `HOTGRAFT_E2E_REPORT` (write a Markdown table of results), `HOTGRAFT_E2E_TIMES` (log per-patch timings), `HOTGRAFT_E2E_HGO` (absolute path of an hgo to test, instead of building one), `HOTGRAFT_E2E_DOCKER` (the docker command, usually `docker`; without Docker, as root on Linux, the path of `e2e/testdata/docker.sh`, which takes its place).

## The test suite of Go

Go comes with about a thousand small programs that test the language, the compiler and the runtime, in `$GOROOT/test`. `e2e/gotest` runs them under `hgo run`, saves each while it runs, and compares what it does then with a fresh start: the output, tracebacks included, and the exit code.

```sh
go run ./e2e/gotest -run '^chan/'       # the programs whose name matches
go run ./e2e/gotest -shard 1/4          # the first of four parts of all of them
go run ./e2e/gotest -go go1.26.12 -v    # with another toolchain, listing every program
```

Each program is saved in two ways. With `new`, it does nothing before, and the save brings the whole program: this tests what a patch loads. With `all`, the program is there already, and the save changes each of its functions except `init`: this tests what a patch finds in the program, and no function may run in its old version afterwards. What was in `main` runs after the save, with the garbage collector all the time.

For a program that does something else than a fresh start, `gotest` prints what both did, the source before and after the save, and the command that repeats it. With `-dir DIR` its files stay in that folder. The exit code is 1.

A restart is right for some programs, and hgo refuses the flags that others need. They are in `e2e/gotest/expected.txt`, by the reason hgo gives. A program that restarts and isn't in the list is a failure: either something that used to patch no longer does, or the list needs it. One that is in the list and patches is only mentioned, so a change that makes more programs patch doesn't have to touch the list at once. Two programs under `skipped` aren't run in one of the two ways, because they depend on the addresses of variables.

The programs aren't in every Go toolchain. The archives of [go.dev/dl](https://go.dev/dl) have them. The toolchains that the go command downloads by itself, for `GOTOOLCHAIN` or a `toolchain` line in `go.mod`, come without them. To test with one of those, give the folder from an archive of the same version: `-tests go1.28rc1/go/test`.

## The history of real projects

`e2e/replay` measures how often hgo patches what people really change, and whether the result is right. It starts a program as it was some commits ago, under hgo, and then saves one commit after the other, as if someone typed them. Everything happens twice at the same time: with `-struct-fields=false` and with the default, `-struct-fields`.

```sh
go run ./e2e/replay -run '^gatus$' -n 40                  # the last 40 commits that change the program
go run ./e2e/replay -run '^gatus$' -mode tests -n 20      # only its tests, with hgo test
go run ./e2e/replay -dir /tmp/replay -run '^gatus$'       # keep everything there, also the records
go run ./e2e/replay -report /tmp/replay/out/*.jsonl       # the numbers of all records
```

After each patch it compares the program with a new start of the same commit:

- **Servers** get the same requests as the program that `go build` makes from that commit, and have to give the same answers.
- **Tests** run with `hgo test`, and have to pass or fail as with `go test`. Many projects have tests that don't pass twice in one process, or whose names have the time or an address in them. So a result that differs only counts if it is not what the second round of `go test -count=2` gives.

An answer that differs is printed with both versions, and it has to be looked into: it can be a mistake of hgo, a function that only runs at startup (hgo names those), or something that is never the same twice. Commits that change `go.mod` always restart and are left out of the numbers.

The projects are in `e2e/replay/projects.go`, each with the commit its history ends at, so that two versions of hgo get the same saves. They are downloaded and run with your rights. This is no part of CI: it takes hours, and a restart is not a failure.

### Results

On 2027-01-01, with v0.8.0 and the three fixes that came out of it, Go 1.27.5 and a busy machine with 4 cores: the last commits of 12 programs. "Live" is the share of the commits after which the program went on running, patched or because nothing in it changed. All others restarted it. In that version `-struct-fields` was off by default, and methods that only templates look up restarted. So by now hgo patches at least what the columns with it say.

| | Servers: commits | live | with `-struct-fields` | Tests: commits | live | with `-struct-fields` |
|---|---|---|---|---|---|---|
| caddy | 30 | 70% | 70% | 75 | 61% | 64% |
| dex | 30 | 63% | 73% | 66 | 64% | 74% |
| gatus | 21 | 81% | 81% | 51 | 88% | 88% |
| glance | 28 | 68% | 75% | 15 | 67% | 73% |
| go-httpbin | 28 | 50% | 57% | 20 | 75% | 80% |
| gotify | 20 | 50% | 55% | 41 | 46% | 63% |
| memos | 29 | 79% | 79% | 50 | 74% | 76% |
| nats-server | 12 | 83% | 92% | – |  |  |
| ntfy | 25 | 44% | 52% | 38 | 39% | 45% |
| opengist | 28 | 43% | 43% | 55 | 51% | 60% |
| pocketbase | 23 | 43% | 43% | 30 | 43% | 43% |
| soft-serve | 25 | 72% | 72% | 47 | 49% | 51% |
| **All** | 299 | 62% | 65% | 488 | 60% | 66% |
| With an embedded file | 45 | 0% | 0% | 38 | 0% | 0% |
| Only code | 254 | 72% | 77% | 450 | 65% | 71% |
| … up to 10 lines | 85 | 91% | 93% | 116 | 84% | 93% |
| … 11 to 50 lines | 90 | 77% | 82% | 167 | 71% | 77% |
| … 51 to 200 lines | 61 | 57% | 61% | 136 | 49% | 53% |
| … more than 200 lines | 18 | 17% | 28% | 31 | 32% | 35% |

- **Time.** A patch took 1.9 seconds for a server and 1.4 for tests, a restart 11.4 and 10.3 (medians, with `-struct-fields=false`). These are whole commits, often with several packages, two programs at the same time, so only compare them with each other. Most of it is the Go compiler, which compiles a changed package whole. That shows with nats-server, which has 148,000 lines in one package: there a patch takes as long as a restart. On an idle machine a save took 8 to 9 seconds, 6 of them in the compiler and 0.4 for the patch itself.
- **Wrong answers.** With `-struct-fields=false`, the patched servers got 3,894 requests, and one answer was not that of a new start: glance sets the height of an `iframe` when it reads its configuration, and that code had run already. hgo names functions that [only run at startup](../guide/what-patches-live.md#what-was-made-at-startup), but not this one, as it is called through an interface and could be called again. Of 59,566 test results none was wrong. In 27 of the 269 patches some tests could not be compared, since they don't run twice in one process without hgo either; most of them are in pocketbase's `core`.
- **Not in the numbers:** 215 commits that change `go.mod`.

What made hgo restart, by the number of commits. A commit can have several reasons, but hgo doesn't look at the code if an embedded file changed.

| | Servers | with `-struct-fields` | Tests | with `-struct-fields` |
|---|---|---|---|---|
| `embedded file changed` | 45 | 45 | 37 | 37 |
| `type changed` | 43 | 18 | 98 | 33 |
| `initialization changed` | 14 | 19 | 33 | 45 |
| `signature changed` | 14 | 8 | 18 | 4 |
| `method set changed` | 4 | 6 | 14 | 17 |
| `new global set by init` | 6 | 6 | 10 | 12 |
| `runs only once` | 0 | 0 | 10 | 15 |
| `initial value changed` | 3 | 4 | 4 | 5 |
| `global changed type` | 3 | 4 | 5 | 8 |
| **Commits that restarted** | 115 | 104 | 195 | 168 |

An embedded file is the most frequent reason for servers: a template, a script or style that the program serves, a translation or an API description. What could be done about these reasons is in the [backlog](https://github.com/hamdiwanis/hotgraft/blob/main/backlog/fewer-restarts.md).

## Continuous integration

Every push and pull request, and a weekly run, runs the unit and end-to-end tests on:

| | Go 1.25 | Go 1.26 | Go 1.27 |
|---|---|---|---|
| Linux amd64 | ✅ | ✅ | ✅ |
| Linux arm64 | ✅ | ✅ | ✅ |
| macOS arm64 | ✅ | ✅ | ✅ |
| macOS amd64 | ✅ | ✅ | ✅ |
| Windows amd64 | ✅ | ✅ | ✅ |
| Windows arm64 | ✅ | ✅ | ✅ |

plus `gofmt`, `go vet` on the whole module, a build of `hgo` without cgo, a dev-mode build of the examples, a check that the newest Go release still matches its tables and the shared object-format files, and on Linux amd64:

- the [files of a release](releases.md), built twice to see that they come out the same, and the end-to-end tests with the hgo from them, built with Go 1.27, on Go 1.25 and 1.26;
- `TestContainer`.

[The programs of Go's test suite](#the-test-suite-of-go) run once a week, and by hand, on Linux amd64 with each of these Go versions and a release candidate, if there is one: the workflow [gotest](https://github.com/hamdiwanis/hotgraft/actions/workflows/gotest.yml). They don't run for pull requests. What `actions/setup-go` installs has the programs, for a release candidate too.

The tests of the VS Code extension run on Linux, macOS and Windows with one Go version.

When there is a release candidate of the next Go version, a separate job runs the same tests with it on Linux (amd64 and arm64), macOS arm64 and Windows amd64. A failure there does not fail a pull request, since the candidate may be at fault, but it does fail the weekly run.

Sometimes GitHub has no Apple silicon machine free and gives a job up before it began (`The job was not acquired by Runner`). If a run failed for nothing else, the workflow [rerun-lost-jobs](https://github.com/hamdiwanis/hotgraft/actions/workflows/rerun-lost-jobs.yml) starts those jobs again, up to three times. It never repeats a test that failed.

## In an emulator

Without the hardware, Wine runs the Windows tests on Linux, and qemu's user mode the arm64 ones, with `binfmt_misc` to start the programs that `hgo` builds. That finds most mistakes before a push. It does not replace CI on real machines:

- Neither shows a missing flush of the instruction cache, or what a core sees of another one's writes without it. `TestFlushThunksFirst` checks the order of the steps instead.
- qemu's user mode has no `ptrace`, so nothing with a debugger runs there. Version 8.2 can hang when a program starts another one; 11.0 did not.
- A program starts slowly in qemu. `TestCrash` and `TestEmbedOwn` fail there if it writes to its file only after `hgo` looked, and `TestLinkname`, which starts 40 processes, on a busy machine if that takes more than the 5 seconds a request may take.
- Wine (9.0 and 12.0-rc3) has no Unix-domain sockets, which `hgo` needs to talk to the agent. It takes a copy of Go whose `net` package sends them over TCP. Wine 9.0 also reports symbolic links as made that are not there, which fails `TestVendorWorkspace` and `TestVendorWorkspaceReload`, and doesn't tell Go 1.28 what it asks before it preempts a goroutine: a program with a goroutine in a tight loop hangs there. Wine 12 does.
- `hgo test` with a downloaded toolchain needs a link to a folder. Wine 9.0 makes neither symbolic links nor junctions, so `TestOverlayGo` fails there. Wine 12 makes both, also to another drive and with spaces in the path. But where Windows removes only a junction, Go's `os.RemoveAll` empties the folder it leads to in Wine: don't point one at files you need.
- Neither version of Wine passes Ctrl-C on to `hgo`: without a console it can't be sent, and in one it doesn't arrive. `TestRestartCommand`, `TestHgoTest` and `TestInitsTests` fail at their ends for that, and `TestHgoTestExit/interrupted` passes without checking anything.
- There is no such thing for macOS. `go vet` with `GOOS=darwin` checks the types, and needs a C compiler for macOS with cgo on.

## Third-party programs

Two open-source programs run under `hgo` exactly as published, with `git status` clean throughout:

**[go-httpbin](https://github.com/mccutchen/go-httpbin)**: a handler's string literal and expression, a helper, middleware built at startup, a generic function, a function in a subpackage, a constant used by 9 functions, a new std import, and a new import with `init` code all patch live in 45–300 ms. A struct field added restarts, and a compile error is refused while the program keeps running.

**[glance](https://github.com/glanceapp/glance)**: a widget's render method, an HTTP handler and a startup helper patch live in about 300 ms; its main package is about 10,000 lines and is compiled whole for each patch.

## Bugs the tests have caught

A few of the problems these tests found, to show what they guard against:

- **Cross-modifying code on x86.** Writing the jump with one atomic store was enough on arm64, but on real x86 hardware a core that had already fetched the old bytes could run a mix of old and new. Found by the soak on CI; fixed by stopping the world and serializing cores.
- **Far-call stubs and preemption.** When loaded code ended up far from the program, the loader routed calls through a register that Go's async preemption doesn't save, and a preempted goroutine jumped to garbage after ten minutes of patching. Fixed by the in-binary code pool, so calls are always direct.
- **Same-length string edits** (`"v1"` to `"v2"`) were invisible to the diff, because it fingerprinted a string header rather than the string. Fixed by fingerprinting local data by content.
- **Saves during a patch** were sometimes lost. Fixed by comparing against the snapshot a patch was built from.
- **Closures that read the wrong variable.** An edit that made a closure use another captured variable of the same type kept the closure's layout, so existing closures ran the new code and read the old variable. Closures are now compared by what they capture.
- **Code that came back.** A function deleted by one save and pasted back changed by the next ran its old body, since the diff only looked at the last save. hgo now remembers what the process has.
- **Preempted leaf functions.** Stopping the world was thought to keep goroutines out of a function's first bytes, but the runtime can preempt a small leaf function between its first instructions, and a goroutine resumed inside the new jump. `TestRedirectLeafUnderLoad` crashed amd64 within a few cycles; fixed by checking goroutine stacks before writing.

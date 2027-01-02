# Changelog

All notable changes to hotgraft. Versions follow [Semantic Versioning](https://semver.org/); before 1.0, minor versions may change behaviour.

## v0.9.0 — 2027-01-02

### Added
- Files embedded with `//go:embed` can change in the running program, if it says that it can take them: `reload.OnEmbedChange` registers a function that makes again what the program made of them, such as parsed templates. Without one, such a save restarts the program, as before. `-live-embeds` does it for a program that serves its files as they are, without a change to its code. [More](https://hamdiwanis.github.io/hotgraft/guide/projects#embedded-files-without-a-restart)
- The `patched` event of `-json` has the embedded files in `files`, and the `-on-patch` command gets them in `HOTGRAFT_FILES`.

### Changed
- `-struct-fields` is no longer experimental, and on by default: changed struct fields and tags patch live if the program has no value of the old type in use, and restart with the reason otherwise. In the history of 12 open-source programs, that saves one restart in ten under `hgo run` and one in seven under `hgo test`. The program needs more memory for it under `hgo`, up to twice as much. `-struct-fields=false` turns it off. [Struct fields](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#struct-fields)
- An exported method that is new, removed or has another signature patches live in a program that looks methods up by name only in templates (`text/template`, `html/template`), and a template can use it right away. It restarted the program, with `... and text/template looks up methods by name`. Programs in which other code looks for methods, such as GORM, `net/rpc` or testify's suites, still restart. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#methods-for-templates)
- A save that changes the fields of a type and also adds an error (`var ErrFull = errors.New("full")`), another variable with a computed value, or a package that has one, is patched. It restarted the program with `new code has to be initialized before`. It still does if the code that computes the value could have to do with the type.
- If changed struct fields restart the program because hgo was built with an older Go than the program, as after an update from Go 1.26 to 1.27, hgo says that it has to be installed again.
- A changed initial value that has to be computed no longer restarts the program if it only is a value: a regular expression, a template, a row in a map literal, an error, a table that a few calls build. hgo computes it again, with those that are computed from it, and sets it with the patch. It restarts, and says why, if code may have changed or copied the old value, if startup used it, or if computing it did more than that. Before it sets the new value, it looks through the program's memory for anything that still has the old one. [Computed values](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#computed-values)
- Removing a global with such a value, and moving one to another line or file, no longer restarts the program either.

### Fixed
- A new exported method was not seen by code that goes through the methods of a type with `reflect.Type.Methods` or `reflect.Value.Methods` (Go 1.26), or that looks methods up by name in a generic function. The program restarts now.
- With `-struct-fields`, a save that changed a tag and also added a variable or a package whose first value depends on it (`var page, _ = json.Marshal(user)`) was patched, and the new value had the old tag. The program restarts now.
- With `-struct-fields`, a cache of the program that has a nil pointer of a changed type as its key (`cache[(*User)(nil)]`) was not noticed, and kept what it knew about the old fields. The program restarts now, or empties the cache itself with `reload.BeforeTypeChange`.
- With `-struct-fields` on a Mac with an Intel processor, a program with large variables (160 MiB, for example) or a large heap could restart instead of being patched, with `no free memory within 1536 MiB of the program's code`.
- The first save after a start restarted or wrongly changed a program that writes to a file that it embeds while it starts, if hgo had compiled its packages before it wrote. The program is patched now, and keeps the contents that it has.
- If a program crashed right after it had started, hgo could say `program exited before the agent started` instead of reporting the crash.

## v0.8.1 — 2027-01-01

### Fixed
- After a save that deleted a package together with its last import, `hgo` reported `go list: exit status 1`, for this save and every later one, until it was started again. The same happened with a mistake in a package that the program no longer imports.
- On Linux, every save restarted a program that imports package `plugin`, or has a dependency that does, with `the program file on disk is not the running program`.
- A save that added or removed a closure in a function that nothing in the program uses could make the next save restart the program with `loader panic: runtime error: index out of range [-1]`.

## v0.8.0 — 2026-12-27

### Added
- `reload.BeforeTypeChange` registers a function that empties a cache of the program right before `-struct-fields` changes the fields of a type, so that the save is patched instead of restarting the program. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#emptying-a-cache) With `reload.OnPatch`, a program can also [keep the values](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#keeping-values) through the change.

### Changed
- `-struct-fields` patches types that went through `encoding/gob`, `yaml.v2`, `yaml.v3`, `validator`, `gin`, `sqlx`, `gorm`, `pgx`, `gorilla/schema`, `goccy/go-json` or `json-iterator`, and types that are used with iterators (`slices.Values`, `maps.Values`) or passed by value to a generic function. Generic types can change themselves (`type Page[T any] struct`), and so can those with a single field, a string or a slice. They restarted the program. [Struct fields](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#struct-fields)

### Fixed
- The first save restarted a program in which more than a quarter of the functions are generic, with `the program file on disk is not the running program`. With Go 1.28, one that uses `pgx` is enough.
- With `-struct-fields`, a program that decodes with `goccy/go-json` before v0.11 went on to write the fields where they were before the change. That gave wrong values and could damage the program's memory.
- With `-struct-fields`, an old value inside a value of a generic type, such as `Box[User]`, could go unnoticed if another type had the same fields as `User` and was used with `Box` too. The program was patched instead of restarted, and read that value wrong.

## v0.7.0 — 2026-12-26

### Added
- `-struct-fields` for `hgo run` and `hgo test`, experimental and off by default: changed struct fields and tags patch live if the program has no value of the old type in use, and restart with the reason otherwise. [Struct fields](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#struct-fields)

### Changed
- Go code in a package that uses cgo patches live. Every save in such a package restarted the program. A change in the C code still does, and so do the first call of a C function and any change in a package with `//export` functions. [cgo](https://hamdiwanis.github.io/hotgraft/guide/projects#cgo)
- Editing a generic function, or a method of a generic type, patches live in more cases if a closure from before an earlier patch, a running loop or `main` calls it. It always restarted then, with `may now keep a variable on the stack of ...`. Now it does if the function keeps or returns more than before, as with other functions, or if hgo can't tell. The same goes for a function that begins to pass a string to one written in assembly, such as `strings.Contains`. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#pointers-to-the-stack)

### Fixed
- On amd64, a breakpoint that is set in a small function after it was patched no longer crashes the program. Without `-debug`, one on the second line or later of a function that calls nothing and has no stack frame could end up inside the jump to the new code, and so could one on a function that begins with a loop. [More](https://hamdiwanis.github.io/hotgraft/internals/how-it-works#breakpoints)
- On amd64, the first patch of a function that is called all the time could take most of a second or restart the program, for about one function in ten. It is now as fast as for any other function. [More](https://hamdiwanis.github.io/hotgraft/internals/how-it-works#_5-redirect)
- On Linux and macOS, the program ends if hgo is killed (`kill -9`, or by the system when memory runs out). It kept running, and could keep its port. So do the command of `-on-patch`, with what it left in the background, and the tests of `hgo test`. [More](https://hamdiwanis.github.io/hotgraft/internals/platforms#if-hgo-is-killed)

## v0.6.0 — 2026-12-25

### Added
- A function whose signature changed patches live if the same save updates all its callers: a new parameter or result no longer restarts the program. It still does if something could call the old version afterwards, and hgo says what: the function is used as a value, a loop that calls it is running, or an interface has the method. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#signatures)
- Changing the initial value of a global patches live: a limit, a string, a row in a table of structs. The program gets the new value if the variable still holds the old one and nothing at startup used it, and restarts with the reason otherwise. hgo names the variables with the patched functions (`patched main.limits`), and so do `-json` (`variables`), `-on-patch` (`HOTGRAFT_VARS`) and `reload.OnPatch` (`Patch.Vars`). [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#new-initial-values)
- A new method with a value receiver patches live, like one with a pointer receiver, and so does removing one or changing its signature. All of these restarted the program with `type changed`. They still do if an interface or a lookup by name can find the method, and hgo says which. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#methods-and-interfaces)
- New globals whose initial value is computed (`var re = regexp.MustCompile(...)`, `var cache = newCache()`, a map literal) patch live. hgo runs the code when it applies the patch, before the new code can use them, and restarts if the value could differ from the one after a start. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#new-globals-with-a-computed-value)
- `hgo run -on-patch CMD` runs a shell command after each save that is live, patched or with a restart, for example to refresh a browser. It gets the patched functions and the program's process id in environment variables. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#on-patch)
- Package `reload`: `reload.OnPatch` registers a function that the program runs after each patch, to build a router, templates or a cache again. In a normal build it does nothing. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#what-was-made-at-startup)
- hgo says if nothing calls a patched function again, since only `main`, an `init` function or an initial value did when the program started: `main.routes is only called at startup: reload.OnPatch or hgo restart runs the new code`. `-json` has them in the field `startup_only` of `patched`. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#what-was-made-at-startup)
- `hgo run -json` writes what happens as JSON, one object per line, for editors and scripts. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#json)
- `hgo test` runs the tests of a package, and again after each save, with the output of `go test`. It patches the test program, so what `TestMain` set up, such as a database container, is there for every run. It restarts if a save changes something that ran before the tests, and says when a run starts with variables that an earlier one changed. `hgo test -fresh` runs `go test` itself after each save, with any flags and packages. [More](https://hamdiwanis.github.io/hotgraft/guide/hgo-test)
- An extension for VS Code, in [`editors/vscode`](https://github.com/hamdiwanis/hotgraft/tree/main/editors/vscode): it runs hgo, shows what each save did and why the program restarted, and puts compile errors in the Problems view. It has to be packaged from the folder; it is in no marketplace. [More](https://hamdiwanis.github.io/hotgraft/guide/editors)
- Saving a file that a package embeds with `//go:embed` restarts the program right away, with the reason (`embedded file changed: web/index.html`). So does adding a file to an embedded folder or removing one. Nothing happened until the next save of Go code in that package. What the program itself writes to such a file while it starts, or right before it crashes, doesn't.
- The Go 1.28 release candidate (go1.28rc1) works. Its support is not final until Go 1.28 is out.
- `hgo run` takes the flags of `go build`: `-mod`, `-modfile`, `-overlay`, `-trimpath`, `-C`, `-o`, `-p`, `-x`, `-work`, `-a` and others, next to `-tags` and `-ldflags`. They hold for the first build and for every patch. `-gcflags='all=-N -l'` is the same as `-debug`. Those that hgo can't do, such as `-race`, it refuses with the reason. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#build-flags)
- From this release on, there is hgo as a [binary](https://hamdiwanis.github.io/hotgraft/getting-started#binaries) for every platform, with checksums, an SBOM and build provenance. [Releases and support](https://hamdiwanis.github.io/hotgraft/project/releases) says how to check them, and what is supported.
- `hgo run -debug` builds the program and its patches without optimizations, so that a debugger finds every variable. `hgo patch -debug` patches a program built that way.
- A restart builds first. The old program runs until the new one is ready, instead of being gone for the whole build. If the build fails, it goes on, and the next save tries again. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#output)
- When the program crashes, by a panic for example, hgo stays, says so, and starts it again with the next save. It used to exit. Without a terminal and without `-json`, as in CI, it still exits with the program's exit code, and so it does for a program that ends in any other way. `-json` has a new event for it, `crashed`. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#stopping-and-exit-codes)
- `hgo restart`, in another terminal, makes `hgo run` build the program and start it again, also after a crash or a build that failed. [More](https://hamdiwanis.github.io/hotgraft/guide/cli#hgo-restart)
- On Linux, `hgo run -debug` shows patched functions to an unmodified Delve, in static programs too: breakpoints, stepping, parameters, variables and types work in them as in a fresh build, whether Delve attaches after a patch or is attached when it comes. Breakpoints that were set in a function before it is patched stay in the old code, and hgo says when to set them again. gdb no longer finds the program's own packages in a program started with `-debug`.
- hgo says when a patched function runs on with its old code, because it is in a loop that never ends: `main.loop still runs its old code`. It only said `patched`, and nothing happened. `-json` has a new event for it, `still_running`. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#when-does-new-code-run)
- A page about [debugging](https://hamdiwanis.github.io/hotgraft/guide/debugging): how to attach, what a debugger sees of a patched program, and what it doesn't.

### Fixed
- A save that changes several packages takes effect in one moment. hgo compiled all of them first, but then patched one after another. A constant that many packages use was new in some and old in others for as long as that took: 2 seconds in a large program, whose handlers panicked over it. Now the program gets all new code in one request, loads it, and redirects every function in one stop. If anything fails before that, the old code runs on untouched.
- Files saved while hgo compiles an earlier save no longer end up in the program one by one. The compiler read the new version of one file and hgo missed the package, or the embedded file, that was saved with it. The result was an error message about code that was fine (`undefined: b.New`), or for some seconds a program with half of the save. hgo now starts over with everything that was saved.
- A save that makes hgo compile many packages, such as a changed constant that half of the program uses, takes about 40% less CPU time. Packages that don't import each other are now compiled at the same time, as many as there are cores (or as `-p` says), and each once instead of twice. If you save again meanwhile, hgo stops the compilers whose files changed.
- hgo no longer takes more memory with every save. It kept the last 16 objects it had compared, with everything in them, and for a large package that is more than 100 MB each: 2.5 GB after 12 saves of nats-server. Now it keeps what a comparison needs, and of large objects only the last one.
- An edit that makes a function keep a pointer it only looked at before (`queue = append(queue, job)`) no longer corrupts memory. Old code went on passing it variables on its stack, every value kept from there was overwritten, and the garbage collector ended the program with `found bad pointer in Go heap`. Now callers in other packages are compiled again and patched too, and the patch takes effect when no goroutine is in the old version of a caller. If one stays there, such as a loop, the program restarts. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#pointers-to-the-stack)
- A new name in the middle of an `iota` block restarts the program: `constants renumbered: main.Shipped was 1, which is main.Packed now`. hgo patched it, and what the program had stored as `Shipped` was `Packed` from then on. The same goes for flags, for names that swap or are removed from the middle, and for the constants of a type like `type Kind string`. New names at the end and single constants stay live. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#renumbered-constants)
- A function that begins to write to a `[]byte` it gets no longer writes to the string its caller made that of, which ended the program with a fault.
- A function of one package that uses a new one of another package gets that function's own constants and strings. If both had literals that the compiler keeps outside the code, the new function could print another function's.
- The `init` of a package that a patch brought in no longer runs a second time when a later patch brings in another package that imports it.
- The first use of `os/exec`, `signal.Notify`, `debug.SetGCPercent` or a `delete` on a map with 32-bit keys patches live. It restarted with `needs code the running program does not have`: the runtime has that code, under another package's name, and hgo didn't look there.
- On macOS on Apple silicon, the first use of a function that needs another system call, such as `exec.Command`, patches live. It restarted with `the program is too large to patch on arm64`: the system's libraries are 2 GiB away from the program there, and calls of them got the same treatment as Go code, for which that is too far.
- Writing `interface{}` as `any` in a signature, `uint8` as `byte` or `int32` as `rune`, patches live. It restarted, although the types are the same.
- `hgo run ./cmd/server` works in a folder that the shell reached by a symbolic link. The program ran without its agent, and hgo waited for it for good.
- Programs whose `go.mod` requires hotgraft's module build under `hgo run` if they have a `vendor` folder, or a `go.work` that uses or replaces it.
- Backup and swap files that an editor leaves in an embedded folder no longer turn the next patch of that package into a restart.
- On Windows, a nil dereference in patched code is a panic that the program can recover from, as in a fresh build: `net/http` prints it and goes on. It ended the program.
- On amd64, a function that goroutines call without a pause could take seconds to patch, or a restart: about one in ten, and any that had been patched before.
- A new import in a program with a `default.pgo` no longer restarts it. hgo now builds without the profile.
- A breakpoint at the start of a function no longer makes a patch of it crash the program. A debugger saves the byte it replaces and puts it back when the breakpoint is cleared; by then it was in the middle of hotgraft's jump. The patch is refused now, and hgo asks to clear the breakpoint and save again. It does not restart a program that is being debugged for this.
- A breakpoint set in a small function that is patched already no longer crashes the program on amd64, if the function has a stack frame. It used to change the jump that hotgraft had written over the function's first 5 bytes. The jump now goes behind the instructions that set up the frame, so such breakpoints also no longer stand in the way of a patch.
- hgo no longer kills a program that stands at a breakpoint for more than a minute after a save. It waits until the debugger lets the program go on, and says so. Ctrl-C ends the wait, and hgo exits even if the debugger still holds the program. `-json` reports the wait as `waiting_for_debugger`, and a patch refused because of a breakpoint as `refused`.
- Patching a small function while a goroutine is in its loop no longer crashes the program. Some loops (`for l.next != nil { l = l.next }`) begin inside the 5 bytes that the jump to the new version takes on amd64, and the goroutine came back to the middle of it. hgo now waits until no goroutine is in such a function, and restarts if one stays for more than a second.
- Build flags in `GOFLAGS` have the same effect as on the command line. `-ldflags` and `-gcflags` there were ignored, and so were `-asmflags`, `-buildmode` and others that hgo now refuses; with `-trimpath`, patched functions had full paths in stack traces.
- A patch that is the first to use a variable set with `-ldflags -X` restarts, with the value there. The variable was empty.
- A save that imports a module `go.mod` doesn't require is a compile error, as with `go build`. hgo built its copy of `go.mod` with `-mod=mod`, so the program ran under `hgo run` and then failed to build without it.
- On arm64, a patch of a program with 128 MiB or more of code, embedded files and large variables restarts it, and hgo says that the program is too large. Patched code is further away then than one jump instruction reaches. From about 80 MiB, the same happens after many patches. hotgraft used a sequence of five instructions there, which crashed the program if a goroutine was in a loop at the start of the old function.
- On Windows on arm64, patching a function while goroutines enter it could make another core run code that was not in memory yet from its point of view. The code is flushed from the caches now before anything leads to it.
- On macOS, a save no longer restarts a program that has no free file descriptors at the moment. The system drops the connection from hgo then, and hgo asks again now.
- On Windows, a save no longer ends in an error (`being used by another process`) if hgo, or the go command that it runs, reads the file at the moment in which the editor replaces it. hgo tries again now. The same goes for a restart while a virus scanner, for example, has the program's file open.
- On Windows, programs with a `vendor` folder build under `hgo run` if a module there is replaced with a folder (`replace example.com/lib => ../lib`). The go command said `inconsistent vendoring`.
- `-race` in `GOFLAGS` is refused like the flag. It used to get through, and the first patch ended the program with `fatal error: checkptr`. `-msan`, `-asan` and `-cover` are refused there too.
- A patched function without parameters that recovers a panic no longer ends the program with `fatal error: no deferreturn` if it defers in a loop or has many returns.
- Patching the same functions again and again no longer gets slower. Every copy that an earlier patch loaded was redirected with a stop of the program of its own; now all are in one. After 1,000 patches of one function that goroutines were calling, this step took 2.9 s; it takes 26 ms now.
- A patch that arrives while the program has no free file descriptors is applied once it has some again. The agent used to stop listening for good, and hgo restarted the program a minute later.
- A program that replaces itself with `exec` is restarted if it had patches. It went back to the code it was built from, while hgo reported further patches as if the earlier ones were still there. `hgo patch` no longer compares with what it patched into an earlier process that had the same id.
- A new `String`, `MarshalJSON`, `Unwrap`, `Flush` or other method with a pointer receiver that makes its type implement an interface restarts, and so does removing one. It was reported as patched, but `fmt`, `encoding/json`, `errors`, `net/http` and type assertions went on as before. In programs that look methods up by name, as templates do, this goes for all exported methods. Other new methods stay live. [More](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#methods-and-interfaces)
- A type that gets a method of its own in place of one from an embedded field runs it wherever it is called. Interfaces and method expressions (`(*S).Close`) went on calling the one of the embedded type, and after the reverse edit the one that was gone, while hgo reported the patch. With Go 1.28 the program restarts if an interface or a lookup by name can find such a method.
- A method that one save removes and a later one puts back with another signature restarts the program if an interface has it, and so does a type that comes back with other methods. It was reported as patched, but type assertions still found the old ones.
- A patch that is the first to use a large global map finds it filled, also one of the standard library, such as `unicode.Scripts`, which `\p{Greek}` in a regular expression needs. It was empty. The first run after the update compiles the dependencies again, once. `hgo patch` refuses such a patch, because the program was built without the flag this needs.
- The heap profile has the program's allocations if a patch is the first to use it, by importing `net/http/pprof` for example. It was nearly empty: the linker turns it off in a program that doesn't use it.
- A patch that is the first to import `os/signal`, `runtime/trace` or another package that the runtime has functions for runs the package's `init`. hgo took it for a package that the program has, because of the names of those functions.
- A patch that is the first to use a variable such as `var conf = &Config{Port: port()}` or `var ports = []string{port()}` restarts. The linker had left the unused variable out, and the patch got one without the parts that are computed at startup: the port was zero, and hgo said `patched`.
- A new `import _ "x"` runs the `init` of the package, so a driver or plugin is there without a restart. It was ignored, like a new import that is only used for a constant or a type. Removing an `import _` restarts.
- An edit inside literals nested nine or more deep is noticed. hgo said `no function bodies changed`, or patched the rest of the save without it.
- Editing a function that `go:linkname` gives to another package patches it. It was ignored.
- An edit of only the function that a closure defers, or starts with `go`, reaches closures that exist already, such as handlers registered at startup. hgo reported the patch, but they went on calling the old one.
- Printing a value whose type the program never printed no longer ends it with `fatal error: unreachable method called. linker bug?`. The linker leaves out methods that nothing can call, such as `String` of a type that is never converted to an interface. A patch that needs them now loads them, also those of other packages.
- Types declared inside functions keep their identity. With several of the same name, or one named like a type of the package, a patch could take one for another, which gave garbage or a crash. An edit that changes their [numbers](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#types-inside-functions) restarts.
- Func types, unnamed interfaces with unexported methods and `chan (<-chan T)` are the same types in patched code as in the program. Type assertions and type switches on them failed after a patch (`interface {} is func(), not func()`).
- A new global with a type of another package, such as `var client *http.Client`, is known to the garbage collector. What it pointed to could be freed while in use, which led to garbage or a crash later. Using such a global in a new way no longer restarts, and changing its type to another one of that package does.
- Patched code compares string constants correctly where the compiler reads them in place.
- Changing the size of an array parameter through a constant, or a parameter's type through an alias, restarts. Callers that were running passed the old arguments to the new body, which read garbage.
- The command the docs give for containers works for a module in a git repository: it failed on Linux with `error obtaining VCS status`. CI runs it now.
- hgo works with programs of a newer Go version than it was built with itself. After an upgrade of Go it could stop with `index out of range` at a patch until it was installed again.
- Importing another package under the name of the old one (`example.com/api/v1` and then `v2`, both as `api`), or changing what a type alias stands for, restarts if a signature has a type of it. It patched, since the signature reads the same, and the new code took the old values for the new type: a wrong result or a crash. Closures that hold such a value keep their old code.
- Changing an import that a generic function calls patches the packages that use the function as well.
- Changing the fields of a generic type that another package uses restarts, like those of any other type. If the packages that use it had no type descriptor of it, the program was patched, and the new code read the values it had with the new layout: another field, or memory after the value. The same goes for types declared in generic functions, for a constant that is the length of an array in such a type, and for a generic type that is deleted and comes back changed. One that nothing in the program uses can still change.
- Renaming a type parameter of a generic function, or in the receiver of a method, no longer restarts with `signature changed`.

## v0.5.0 — 2026-12-23

### Fixed

Patches that ran the wrong code:

- A closure that exists already no longer reads the wrong variable when an edit makes it use another one of the same type. hgo now compares what closures capture. Those that can't run the new code keep the old, and hgo says so. A further edit of such a closure used to crash the program.
- Adding or removing a closure no longer makes the ones after it in the function run each other's code.
- A function, method, variable or type that one save deletes and a later one puts back changed is no longer mixed up with the old one: the function ran its old body, the type or variable gave garbage or a crash.
- A name that changes from a function to a variable, or back, restarts instead of crashing.
- Patches are never compiled against a dependency that changed since the program was built. After an edit in a module that a `replace` directive points to, a patch could read the wrong struct field. The on-disk package cache that caused this, and failed builds after a Go upgrade, is gone.
- Editing a generic function patches the packages that use it. It was reported as patched, without effect, if another package declared it. An edit that needs to know more about its type parameters restarts instead of printing garbage.
- Editing a large map literal (more than 25 entries) in a global restarts. It was reported as patched, without effect.
- When a patch brings in packages that don't import each other, all of them are initialized.
- Packages that import a package indirectly are recompiled when its constants, types or generic functions change.

Patches that did not happen:

- A save while the program is being built or restarted is no longer lost, and one during a compile no longer mixes two versions.
- A package that a patch imports for the first time is watched.
- A function that goroutines call without a pause patches at once when the new version uses an argument the old one ignored. hgo waited for a moment that sometimes never came, and restarted.
- Changes to assembly files and to the set of embedded files are noticed.
- The first global with a constant value in a package patches live.

Starting and stopping:

- Programs whose packages take more than 5 seconds to initialize are no longer killed. hgo waits, and starts over if a file is saved meanwhile.
- Programs with a `vendor` folder build, in modules and workspaces.
- Closing the terminal ends the program with hgo (SIGHUP). It kept running.
- A signal during a build ends hgo at once, without leaving temporary files.
- `XDG_RUNTIME_DIR` is ignored if it names a folder that doesn't exist or isn't the user's.
- `HOTGRAFT=off` is refused by `hgo run` with an explanation, and an agent that can't open its socket says why. Both used to end in a time-out.
- Files that go build ignores, such as `_x.go` and the editor locks `.#x.go`, no longer slow down or break patches.
- Several hgo started at the same time no longer fail over the unpacked agent source.
- Sockets left by killed programs are removed by the next `hgo run`.

### Security
- The agent's source in the cache folder is compared with the one in hgo before each use. Without a user cache directory, the cache is a folder private to the user instead of a shared one in the temp directory.

### Changed
- In a very large package, a patch takes about 10% longer: hgo now also asks the compiler what closures capture. Small packages take as long as before.
- hgo uses at most 5% of a core to watch files. With 3,000 files it was 56%.
- After an edit, functions further down in the file that didn't change keep the line numbers they were compiled with in stack traces. This was always so and is now [documented](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#line-numbers).
- `-v` no longer prints `(cached)`; it prints the time of `go list` when hgo had to ask again.

### Added
- Tests that load patches into the test binary (`./agent`), end-to-end tests for the fixes above, and unit tests for the watcher, vendoring, the socket folder and closure matching.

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

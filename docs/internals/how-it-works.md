# How it works

hotgraft has two halves: **`hgo`**, the command you run, and the **agent**, a small package inside your program. `hgo` turns a save into compiled code; the agent loads that code into the process and redirects the old functions to it.

![From save to live code: hgo compiles the changed package, diffs it against the running code, and the agent links the new functions in and writes a jump at each old one](/diagrams/patch-sequence.svg)

## 1. The dev build

`hgo run` builds your program with a few extra flags and one extra file:

- **`-gcflags=all=-l`** turns off inlining everywhere. Otherwise a caller could hold its own inlined copy of the function you edit, and redirecting the function would miss it. Every call now goes through the function's symbol.
- **`-d=wrapglobalmapctl=1`**, another compiler flag for all packages, keeps large global maps that nothing uses yet. The compiler normally puts the code that fills such a map in a function of its own, and the linker drops it with the map, so a patch that is the first to use `unicode.Scripts` or a table of yours would find it empty. The web server in our measurements got 0.3% larger with it, and its start was not measurably slower. Before Go 1.27 the compiler uses one core per package with this flag, so only the builds have it, not the compiles of patches.
- **`-d=zerocopy=0`**, for the build and for patches, makes `[]byte(s)` copy the string even if no function it is passed to writes to it. The compiler leaves the copy out since Go 1.22, and a patch that makes one of them write would write to the string itself.
- **`-ldflags=-checklinkname=0`** lets the agent reach the runtime internals it needs to register new code (`runtime.firstmoduledata` and friends) and to look at goroutine stacks before writing a jump. It is needed on every platform. `-s=false` is added after your own `-ldflags`, since the agent reads the program's symbol table.
- **The agent import.** `go build -overlay` adds a file to your main package that imports `github.com/hamdiwanis/hotgraft/agent`, and a temporary copy of `go.mod` (or `go.work`) points that import at the agent source bundled inside `hgo`, which is unpacked into the cache folder and compared byte for byte before each use. A module whose go line is older than the agent's (1.25) gets a generated `go.work` instead, so its go line, and the language rules that come with it, stay as they are. So does a module with a `vendor` folder, with a vendor folder next to that `go.work` that links to the module's and has a `modules.txt` for the workspace. A program that imports the `reload` package has hotgraft's module among its own requirements; the bundled source takes its place, so that the program and the agent share one package, of the version that fits `hgo`. Your files are never changed.
- **Your build flags**, from the command line and from `GOFLAGS`. hgo reads `GOFLAGS` itself and hides it from the go commands it runs: `go build -ldflags` would replace the `-ldflags` there, and the compiler, which hgo runs for each patch, never looks at it. What `go build` would make of a flag for the compiler, hgo does for a patch: `-trimpath` and `-overlay` become the compiler's own `-trimpath`, which rewrites the file names. An overlay of yours is merged with hgo's.

The binary, and every object hgo compiles while it runs, go in a temporary folder of that run, removed when hgo exits.

When the program starts, the agent's `init` opens a Unix socket in a private per-user folder and waits for requests. Every agent has an id, which hgo gets with the first patch and sends with the later ones: a program that replaces itself with `exec` keeps its process id and its socket's path, but starts again without the patches. Its new agent refuses a patch meant for the program before, and hgo, which also notices that the socket is a new one, rebuilds and restarts the program.

The agent also gives the runtime a second place for what it prints in a crash, with `debug.SetCrashOutput`, unless the program has one: a file that hgo makes before it starts the program. It has hgo's process id in its name, so the agent looks for that of its parent. A program that hgo did not start finds none, and neither does a child of the program, but the program itself does after an `exec`. If there is something in the file when the program has ended with status 2, it crashed.

## 2. Compile on save

`hgo` polls the `.go` and `.s` files of every package the program uses from your module. It lists a folder only when the folder's own modification time changed, and checks the size and time of the files it knows. When one changes, it waits until the files stop changing (editors often write in two steps), then compiles **only the changed packages** with `go tool compile`. Dependencies outside your module come from the same archives your program was linked from; your own packages come from the objects of the code the program is running now, so a package always sees the latest API of the others. Packages are compiled in import order, and a package whose API changed (constants, types, signatures, generic bodies) also has the packages that import it recompiled. So has one with a function that [now keeps a pointer](#_3-find-what-changed). Nothing is patched unless every package of the save compiles.

Files that a package embeds with `//go:embed` are watched as well. `go list` says which they are, and hgo follows the patterns to know in which folders a new one could appear. There can be thousands, so a look at them ends when hgo's share of a core is used up, and the next one goes on from there: `.go` files are checked every time. When one was saved, hgo compares a hash of its contents with that of the contents the program was built with, and if they differ, compiles what else was saved, to know that the program builds, and restarts it.

The compiler gets what `go build` would give it: the module's language version (`-lang`), the embed configuration, the names of the files with `-trimpath`, and the ABIs of the package's assembly functions (`-symabis`). That information comes from `go list`, which takes longer than the compile, so hgo asks again only when the answer can differ: when a package's files, imports, build constraints or embed patterns change, or `go.mod`, `go.sum` or `go.work`. It is kept in memory for the run, never on disk. A typical compile takes 30–50 ms.

When hgo does ask again, it compares the archives of your dependencies with those the program was linked from. If one is different (you edited a module that a `replace` directive points to, or ran `go get`), a patch built against it could disagree with the running program about a type's layout, so hgo restarts.

The compiler gets copies of a package's files, and what hgo finds out about the source itself, such as the package's API, is from the copies too. So all it knows about a package is about one version, also if you save a file and take it back while the compiler runs. A file that is saved again while it compiles, as editors that format on save do, is compiled again. The same goes for all packages of a save together: while they compile, one after another, you may save several files again, and one package would be from before and the next from after. So before hgo does anything with the result, be it a patch, a restart or an error message, it looks whether a file was saved since it began. If so, it starts over, and compiles only what is out of date. Some programs write files all the time. A package that changes alone doesn't hold up the others for more than three rounds, since what was compiled is then what was on disk at one moment. If it is several packages, hgo stops after ten rounds, patches what it has, and warns that it may be a mix.

A save while the program is being built or started counts too: hgo starts over, so that it always knows which code the program runs.

## 3. Find what changed

The new object file is compared with the one the program is running, function by function. Each function is fingerprinted by its machine code and its relocations: what it calls and which globals it uses. References to per-compilation symbols (string headers, closure numbering) are fingerprinted by their content, recursively, so an edit in one function doesn't make others look changed. Instances of generic functions are compiled into the packages that use them, so they are compared there, whatever package declares them. Closures, `defer` and `go` wrappers and range-over-func loop bodies (`F.func1`, `F-range1`) belong to their enclosing function.

**Closures that already exist** need more care, since a closure object holds a pointer to its code and the variables it captured. The compiler names closures by position (`F.func1`, `F.func2`), so hgo matches the old and new ones by their content first, and the ones between two matches in order. It also asks the compiler what each captures, and pairs two only if they capture the same variables, in the same order, the same way. The agent then redirects the old closure's code to the new one's, under its new name. A closure without a pair keeps its old code.

The compiler reports captures with `-d=closure=1`, but then generates code on one core only. So a save is compiled without it, and a second compile, of the same copies, gets the report meanwhile. The diff waits for that only if a function with closures changed.

**Pointers to the stack.** The compiler keeps a variable whose address a function passes on in that function's frame, if the called functions don't keep it. A caller compiled before an edit goes by what was true then. So hgo compares what each function does with its parameters before and after: whether they, or what they point to, are kept, returned, or called. Callers in other packages know this from the package's export data, where the compiler puts a note for each parameter. If one of the notes got weaker, the packages that import it are compiled again too, and patched if their code came out different.

What is left then is old code: calls that began before the patch, and closures and deleted functions that keep their code. hgo remembers which functions these call, for all versions the process has had. If one of them now keeps more, and the code that calls it came out different for the new version, the old code must not run any more once the patch is in. A closure or function that something may still hold can run at any time, and `main.main` never ends, so hgo restarts for those. The others only run on if a goroutine is in them, and that is for the [agent](#_5-redirect) to see. For this hgo needs to know about functions that aren't exported as well. The compiler reports what all of them do with `-m=2`, in the same second compile as the captures. A closure that changed counts as one that keeps more if it shares variables on the stack with the function around it, and so does a generic function: the compiler says nothing about those. hgo waits for the report only if old code calls a function that changed, directly or through others.

**Deleted declarations** stay in the process, so hgo remembers them: one that comes back is compared with what the process has, not with the last save.

**Initial values** that the compiler laid out in the object can be set in the running program, so for a variable whose value differs the diff describes the old one: the bytes of the variable and of the data the compiler made for it (`pkg..stmp_0`, string constants), and what each pointer in them leads to. Whether that is safe depends on other code. What startup made of the old value would stay, so `hgo` follows the relocations from every init function of the package and of those that import it, through functions, function values, tables and the methods of types that become interfaces. If that reaches the variable, or data of its new value that init code fills in, it restarts. This is judged on the code as it is now, not as it was when the program started.

The diff also decides when **not** to patch:

- a changed function or method signature, if something could still call the old version. Signatures are compared on the source, with the names of packages replaced by their import paths. See [Changed signatures](signatures.md);
- a type alias that stands for something else now;
- a changed type descriptor, compared with what it points to, so swapping two fields of the same type counts;
- types declared inside functions whose number changed: their symbols are named by it (`main.row·2`), and hashes of the names are compiled into type switches;
- a global whose type changed, or its initial value if init code computes it, or a new global set by init code;
- a name that was a function and is now a variable, or the reverse;
- a generic function whose dictionary (the types its body needs, passed by its callers) changed;
- changed `init` functions or package initialization code, which only run at startup (closures they create are patched as usual);
- a function that may now keep a variable on the stack of old code that still runs.

Those need a restart, and `hgo run` does it. It builds the new program to another file, since the old one runs until that is done, and the agent, a debugger and Windows need its file. Then it stops the old one and puts the new file in its place. From the first step of the build on, what hgo knows is about the new program. So if the build fails, it doesn't patch the old one any more, and tries the restart again with the next save.

**Method sets** are decided with the agent's help. The process keeps its type descriptors: a patch can't add a method to one, because the descriptor has 32-bit offsets into the binary, and libraries such as `encoding/json` remember what they once found out about a type. So when the methods of a type differ, hgo asks the agent which ones the process's descriptor has. If it has none for the type, the patch brings the new one. Otherwise hgo reads the interface types in the archives of all packages of the program (0.1 to 0.3 s for a web server, once per run, and only then) and restarts if the type implements one of them with the old methods but not with the new, or the reverse. It also restarts for an exported method if the process has a function that the compiler marked as looking up methods by name. It keeps comparing at later saves, since those can bring an interface that a method added earlier makes the type implement.

## 4. Load into the process

A save is one request, however many packages it changes. For each package it names the object, the functions to patch, the variables to set and the closures' new names. The agent links the changed functions of all of them into the running process, as one module, with a modified copy of [goloader](https://github.com/pkujhd/goloader):

- **The program's symbols come from its file.** The agent reads the symbol table once, at the first patch (on Linux from `/proc/self/exe`, the running image itself). It first checks a sample of functions against the running image: a file rebuilt since the program started, or one without a symbol table, is refused with a request to restart.
- **Symbols resolve to the program's own copies.** A patched function that reads a global, calls a helper or allocates a type uses exactly the program's global, helper and type, so state is shared.
- **Types are found by hash.** The linker leaves type names out of the symbol table, and the name that `reflect` gives a type is not unique. The compiler puts a hash of the full name in every type descriptor, so the agent looks for that.
- **Methods the linker left out are put back.** The linker drops methods that nothing can call, such as the `String` of a type that is never printed. When a patch converts such a type to an interface, or uses an interface method that nothing used, the agent loads these methods and enters them in the program's own type descriptors, by the rules by which the linker keeps them.
- **What's missing is loaded too.** A new function, a closure, or a std package the program never linked is loaded from its compiled archive. Packages with `init` code are initialized once, dependencies first, as they would have been at startup.
- **The packages of a save see each other's new code.** They are linked together, so a changed function can call what is new in another package of the save, whichever comes first, and what several of them bring (a type, an instance of a generic function, a new package) is there once. What the compiler numbers in a package, such as `store..stmp_3` for a literal, always comes from the object that the code comes from: another compilation gives the number to something else.
- **New code is registered with the runtime** as an extra module, with its function table, stack maps and GC data. Stack traces, panics and `recover`, profilers and the garbage collector all work in patched code.
- **What a patch adds is remembered.** A global, type descriptor or itab created by a patch keeps one copy; later patches link to it instead of creating it again, so state carries on and a type stays one type to the runtime. A function a patch added can be patched again, and later patches of other packages can call it.
- **A changed signature makes another function.** It takes over the name, and the old one is not redirected. The agent waits until no goroutine is in old code that calls it. See [Changed signatures](signatures.md).
- **New initial values are loaded as data.** The agent adds the value to the patch's module under a name of its own, and copies it into the variable together with the redirects. An object that the variable points to (`&Config{...}`) gets its new contents where it is, since code may have copied the pointer. A slice with the same elements as before keeps its array for the same reason. One that changed gets a new array, so that a loop over it doesn't get rows of both, and `hgo` restarts if the source takes the address of an element. Strings and new arrays stay in the module.
- **All or nothing.** Until the redirect, nothing that runs knows of the new code, and the agent keeps no record of it. Whatever fails before, in any of the packages, leaves the program as it was. A loader panic is caught and reported, and the agent asks for a restart.
- **One thing does run before the redirect:** the `init` of packages that are new to the program. Its calls into the patched functions get the new ones, since they are linked together. But a function that isn't patched itself runs in its only copy, which calls the old ones until the redirect. So the agent follows the references from the `init` code. If it gets to a function of the program in a package that the save changes, or in one that imports such a package, or to a type with a patched method, it asks for a restart instead. If the redirect fails after an `init` ran, it does so too.

Code goes into a **code pool**, a 48 MiB region reserved inside the program's own binary, so it's always within direct-call range of the program's code. See [Memory and safety](memory-and-safety.md).

## 5. Redirect

The first instruction of each old function is overwritten with a jump to the new one: a 4-byte `B` on arm64, a 5-byte `JMP` on amd64 (for some functions it goes [a little further in](#breakpoints)). Callers keep calling the old address and land in the new code. Copies of the function that earlier patches loaded are redirected too. All jumps of a save are written in one stop of the world, so no goroutine finds one new function and then an old one.

How the jump is written safely, while other goroutines may be running the old function, depends on the CPU and OS:

| Platform | Method |
|---|---|
| arm64 (Linux) | Stop the world, write the instruction with one atomic compare-and-swap, flush the instruction cache. arm64 allows changing one `B` under a running core. |
| arm64 (macOS) | Copy the page, patch the copy, and swap it over the original in one `mach_vm_remap`: on Apple silicon a page is never writable and executable at once. Several jumps at once are swapped in the same way with the world stopped. |
| amd64 | Stop the world, check that no goroutine is paused inside the 5 bytes; write; then serialize every core before it runs again (`membarrier` on Linux, the return from the kernel on macOS and Windows). |
| Windows (both) | Make the page writable with `VirtualProtect`, stop the world only for the store, restore the protection and flush the instruction cache. |

Stopping the world parks every goroutine, but that alone doesn't keep them out of the bytes being replaced: the runtime can preempt a goroutine asynchronously at almost any instruction of a small leaf function, which has no stack-check prologue. So when a jump covers more than one old instruction (on amd64, unless the first instruction is at least 5 bytes long or is the stack check, whose following branch is never a preemption point; arm64's jump always takes [one instruction](platforms.md#why-arm64-has-no-far-jump)), the agent walks every goroutine's stack with the world stopped and writes only if none would resume inside any of the jumps. Otherwise it starts the world again and retries all of them a millisecond later, for at least a second.

A goroutine can also come back to those bytes later. A small function without a stack check may begin with a loop (`for l.next != nil { l = l.next }`), whose first instruction is the function's second. If a branch in the old function leads into the bytes being replaced, the agent waits in the same way until no goroutine is in the function at all.

A goroutine that is about to enter the old function needs care as well. Functions check for stack space first, and the scheduler stops goroutines there: in a stub at the function's end that saves the argument registers, calls the runtime, restores them and jumps back to the entry. The stub restores nothing if the function doesn't use its arguments. If the new version does, such a goroutine would enter it with garbage. So the agent first changes the stub's last jump to lead to a few instructions of its own, a copy of the old function's start and a jump to the rest: that goroutine finishes its call in the old version, and every later call gets the new one. (On amd64 there may be no room for the longer jump behind a function; then the agent waits, as above, until no goroutine is in the stub.)

Goroutines already **inside** the old function finish on the old code, which stays in memory.

If hgo found [old code that must not go on](#_3-find-what-changed), the agent waits up to half a second for a stop in which no goroutine has a frame of it, in any version from before the patch, and writes the jumps in that same stop. If there is none, it writes nothing, and hgo restarts the program. It can't be left to a look at the stacks afterwards, as for [changed signatures](signatures.md): the old code would pass its variables to the new function until then. Nor could the callers be redirected first and the function later, since their new code would run with the old function for a while, a mixture that no version of the source ever was.

Variables that get a new initial value are written in the same stop of the world, after the jumps: a variable and the code that uses it change together, in all packages of the save. If a jump can't be written, no variable is, and the other way round, the agent looks at all variables before it writes the first jump. [Memory and safety](memory-and-safety.md#writing-a-variable) says when that is safe; if it isn't, the program restarts and nothing was written. Callers of a function whose signature changed count as old code that must not go on if there are variables to set.

After that, the agent calls the functions the program registered with [`reload.OnPatch`](../guide/what-patches-live.md#what-was-made-at-startup), in a goroutine of their own. `reload` and the agent only share a list of functions (`internal/onpatch`), so the package brings nothing of the loader into a normal build.

### Breakpoints

A debugger sets a breakpoint by writing an instruction over the program's code (`INT3`, one byte, on amd64; `BRK`, four bytes, on arm64). When the breakpoint is cleared, or the debugger detaches, it writes the old bytes back. If a jump was written there meanwhile, the old byte ends up in the middle of it and the next call goes anywhere.

So the agent knows what the bytes it replaces must be: those in the program's file, or the jump it wrote there itself. For code that a patch loaded, it notes them right after loading. It compares them for every function of a patch, and every copy of it that an earlier patch loaded, before it loads the patch, and again with the world stopped before it writes the first jump. If a breakpoint is there, the whole patch is refused, with all packages of the save, and nothing changes. `hgo` then asks for the breakpoint to be cleared instead of restarting the program, since someone is debugging it. If the bytes differ in another way, something else patches the program, and `hgo` restarts it.

Stopping the world does not stop a debugger, which is another process. So the write itself is a compare-and-swap: a breakpoint that is set after the last look is seen by the instruction that would overwrite it. The jumps written until then are taken back. On macOS on arm64, where a whole page is swapped, that is not possible: a breakpoint that is set in the few microseconds between the last look and the swap is lost.

A breakpoint further into the old function does no harm.

One that is set after the patch is out of the agent's hands, so on amd64 the jump keeps clear of the usual places. The start of most functions is their stack check, where debuggers don't put breakpoints. A small function that calls nothing has none; it sets up its frame (`PUSHQ BP`, `MOVQ SP, BP`, `SUBQ $24, SP`), and a breakpoint on the function goes behind the first or second of these instructions. There the jump goes behind the frame, to a few instructions that take it down again and jump on to the new version. The instruction it replaces is nearly always longer than the jump, so no breakpoint can be inside it. What remains are small functions without even a frame: a breakpoint on their second line can be in the middle of the jump ([what to do](../guide/debugging.md#functions-without-a-frame)). On arm64 the jump is one instruction, as a breakpoint is.

### Debug information

With `hgo run -debug` on Linux, a debugger sees patched functions. The compiler writes debug information (DWARF) into every object, also into those of patches, and `cmd/link` puts it together for a program. For patches hgo does that, in `internal/debuginfo`: it copies what the compiler wrote about each function, fills in the addresses where the agent loaded it, and writes an ELF file that has nothing but debug sections. The types come from the program's own debug information, or from the type descriptor in the object if the program did not have them. The agent only says where it put things. It stays small, and whatever goes wrong with the files goes wrong in hgo.

**How the debugger finds the files.** Delve looks for shared libraries as every debugger does: the `.dynamic` section of the program's file leads to a list (`r_debug` and `link_map` of `<link.h>`) that the dynamic linker keeps in the program's memory. Delve reads it when it attaches, and whenever the program stops. A static Go program has neither. So the agent keeps a list of its own, in the same form, and after the build hgo changes the *section headers* of the program's file: `.dynamic` is where the agent's variable is. The system and the dynamic linker go by the program headers, and never notice. In a program that is linked dynamically, the entries of the dynamic linker follow after hgo's, so libc is still there. The list changes with one atomic store, so a debugger that stops the program in the middle finds the old list or the new one.

**What is in them.** The debug information of a running program's file can't change, and Delve would go on to find the old lines there. So before the program starts, hgo moves the debug information of its own packages to a file that is on the list from the start. (In the program's file these units get another abbreviation, under which they have no content. Nothing moves, and dependencies stay as they are.) After that there are two cases:

- **No debugger is attached.** hgo replaces the list. The packages that changed are described anew as a whole, from the newest objects, as if the linker had put the code where it is. A function that is not patched, but moved in the file, gets its new lines that way. The old code of a patched function is described as `NAME·replaced`: without lines, and with the address of the new code as its *trampoline*, which is how DWARF calls code that only leads somewhere else. Delve sets no breakpoint by line there, and steps through it.
- **A debugger is attached.** Delve keeps every file that it has read, so hgo can only add some. For an address that several functions cover, Delve takes the one that starts first. So a new description of code that it knows already starts one byte earlier than the last, with a name that differs by an invisible character: Delve refuses to set a breakpoint twice at one address. What this can't take back is in [the guide](../guide/debugging.md#save-while-debugging). hgo knows from `TracerPid` in `/proc/PID/status` that the debugger is gone, and replaces the list then.

**Old code has to be known for what it is.** After each patch hgo knows, for every copy of a function in the program and in the pool, which object it is from. If the code there is the same as in the newest object, apart from what the compiler numbers, it gets the newest lines. If not, it is `·replaced`, and the debugger shows nothing.

If the files can't be made, hgo hides the packages that changed instead, and says so. The patch doesn't wait for any of this: it is live before hgo begins. All this reads what the compiler and the linker wrote for themselves, so a mistake can be a panic. hgo catches it, since it would end the program too. It empties the list then, which hides all of the program's own packages from debuggers that attach later, and leaves it at that until the program restarts.

## Where things live

| Path | Role |
|---|---|
| `cmd/hgo` | The command: dev build, watcher, restart logic, patch requests. |
| `agent` | Runs in your program: socket server, loading, redirecting. |
| `reload` | What programs import to run code after a patch. |
| `internal/build` | Package compiles, what `go list` says about packages, embed and language settings. |
| `internal/diff` | Object diff, closure matching and the "needs restart" rules. |
| `internal/trampoline` | Writing the jump on each platform. |
| `internal/debuginfo` | Debug information for loaded code, for `hgo run -debug`. |
| `internal/goloader` | The modified loader, with a generated slice of the Go toolchain's object reader. |
| `internal/testprog` | Code for the agent's tests to patch. |
| `e2e` | End-to-end tests: real programs, real edits. |

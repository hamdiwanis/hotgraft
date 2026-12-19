# How it works

hotgraft has two halves: **`hgo`**, the command you run, and the **agent**, a small package inside your program. `hgo` turns a save into compiled code; the agent loads that code into the process and redirects the old functions to it.

![From save to live code: hgo compiles the changed package, diffs it against the running code, and the agent links the new functions in and writes a jump at each old one](/diagrams/patch-sequence.svg)

## 1. The dev build

`hgo run` builds your program with two extra flags and one extra file:

- **`-gcflags=all=-l`** turns off inlining everywhere. Otherwise a caller could hold its own inlined copy of the function you edit, and redirecting the function would miss it. Every call now goes through the function's symbol.
- **`-ldflags=-checklinkname=0`** lets the agent reach the runtime internals it needs to register new code (`runtime.firstmoduledata` and friends) and to look at goroutine stacks before writing a jump. It is needed on every platform. `-s=false` is added after your own `-ldflags`, since the agent reads the program's symbol table.
- **The agent import.** `go build -overlay` adds a file to your main package that imports `github.com/hamdiwanis/hotgraft/agent`, and a temporary copy of `go.mod` (or `go.work`) points that import at the agent source bundled inside `hgo`. A module whose go line is older than the agent's (1.25) gets a generated `go.work` instead, so its go line, and the language rules that come with it, stay as they are. Your files are never changed.

The binary, and every object hgo compiles while it runs, go in a temporary folder of that run, removed when hgo exits.

When the program starts, the agent's `init` opens a Unix socket in a private per-user folder and waits for requests.

## 2. Compile on save

`hgo` polls the `.go` files of every package the program uses from your module. When one changes, it waits until the files stop changing (editors often write in two steps), then compiles **only the changed packages** with `go tool compile`. Dependencies outside your module come from the same archives your program was linked from; your own packages come from the objects of the code the program is running now, so a package always sees the latest API of the others. Packages are compiled in import order, and a package whose API changed (constants, types, signatures, generic bodies) also has the packages that import it recompiled. Nothing is patched unless every package of the save compiles.

The compiler gets what `go build` would give it: the module's language version (`-lang`), the embed configuration, and the ABIs of the package's assembly functions (`-symabis`). The `go list` information that needs is cached until the package's files or imports, or `go.mod`, `go.sum` or `go.work`, change, so a typical compile takes 30–50 ms.

## 3. Find what changed

The new object file is compared with the one the program is running, function by function. Each function is fingerprinted by its machine code and its relocations: what it calls and which globals it uses. References to per-compilation symbols (string headers, closure numbering) are fingerprinted by their content, recursively, so an edit in one function doesn't make others look changed. Closures, `defer` and `go` wrappers and range-over-func loop bodies (`F.func1`, `F-range1`) belong to their enclosing function.

The diff also decides when **not** to patch:

- a changed function or method signature, compared on the source, since code compiled for the old one can't call the new body;
- a changed type descriptor, compared with what it points to, so swapping two fields of the same type counts;
- a global whose type or initial value changed, or a new global set by init code;
- changed `init` functions or package initialization code, which only run at startup (closures they create are patched as usual).

Those need a restart, and `hgo run` does it.

## 4. Load into the process

The agent links the changed functions into the running process with a modified copy of [goloader](https://github.com/pkujhd/goloader):

- **The program's symbols come from its file.** The agent reads the symbol table once, at the first patch (on Linux from `/proc/self/exe`, the running image itself). It first checks a sample of functions against the running image: a file rebuilt since the program started, or one without a symbol table, is refused with a request to restart.
- **Symbols resolve to the program's own copies.** A patched function that reads a global, calls a helper or allocates a type uses exactly the program's global, helper and type, so state is shared.
- **What's missing is loaded too.** A new function, a closure, or a std package the program never linked is loaded from its compiled archive. Packages with `init` code are initialized once, dependencies first, as they would have been at startup.
- **New code is registered with the runtime** as an extra module, with its function table, stack maps and GC data. Stack traces, panics and `recover`, profilers and the garbage collector all work in patched code.
- **What a patch adds is remembered.** A global, type descriptor or itab created by a patch keeps one copy; later patches link to it instead of creating it again, so state carries on and a type stays one type to the runtime. A function a patch added can be patched again, and later patches of other packages can call it.
- **All or nothing.** Every redirect is checked before any is written, and the ones written are undone if a later one fails. A loader panic is caught and reported, and the agent asks for a restart.

Code goes into a **code pool**, a 48 MiB region reserved inside the program's own binary, so it's always within direct-call range of the program's code. See [Memory and safety](memory-and-safety.md).

## 5. Redirect

The first instruction of each old function is overwritten with a jump to the new one: a 4-byte `B` on arm64, a 5-byte `JMP` on amd64. Callers keep calling the old address and land in the new code. Copies of the function that earlier patches loaded are redirected too.

How the jump is written safely, while other goroutines may be running the old function, depends on the CPU and OS:

| Platform | Method |
|---|---|
| arm64 (Linux) | Stop the world, write the instruction with one atomic store, flush the instruction cache. arm64 allows changing one `B` under a running core. |
| arm64 (macOS) | Copy the page, patch the copy, and swap it over the original in one `mach_vm_remap`: on Apple silicon a page is never writable and executable at once. The far jump is swapped in the same way with the world stopped. |
| amd64 | Stop the world, check that no goroutine is paused inside the 5 bytes; write; then serialize every core before it runs again (`membarrier` on Linux, the return from the kernel on macOS and Windows). |
| Windows (both) | Make the page writable with `VirtualProtect`, stop the world only for the store, restore the protection and flush the instruction cache. |

Stopping the world parks every goroutine, but that alone doesn't keep them out of the bytes being replaced: the runtime can preempt a goroutine asynchronously at almost any instruction of a small leaf function, which has no stack-check prologue. So when a jump covers more than one old instruction (on amd64, unless the first instruction is at least 5 bytes long or is the stack check, whose following branch is never a preemption point; on arm64, the 20-byte far jump used when the new code is more than 128 MiB away), the agent walks every goroutine's stack with the world stopped and writes only if none would resume inside the jump. Otherwise it starts the world again and retries a millisecond later, for up to a second. Goroutines already **inside** the old function finish on the old code, which stays in memory.

## Where things live

| Path | Role |
|---|---|
| `cmd/hgo` | The command: dev build, watcher, restart logic, patch requests. |
| `agent` | Runs in your program: socket server, loading, redirecting. |
| `internal/build` | Package compiles, `go list` caching, embed and language settings. |
| `internal/diff` | Object diff and the "needs restart" rules. |
| `internal/trampoline` | Writing the jump on each platform. |
| `internal/goloader` | The modified loader, with a generated slice of the Go toolchain's object reader. |
| `e2e` | End-to-end tests: real programs, real edits. |

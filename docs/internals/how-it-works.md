# How it works

hotgraft has two halves: **`hgo`**, the command you run, and the **agent**, a small package inside your program. `hgo` turns a save into compiled code; the agent loads that code into the process and redirects the old functions to it.

```mermaid
sequenceDiagram
    autonumber
    participant You
    participant hgo
    participant Go as go tool compile
    participant Agent as agent (in your program)
    You->>hgo: save main.go
    hgo->>Go: compile the changed package
    Go-->>hgo: object file
    hgo->>hgo: diff against the running code
    hgo->>Agent: load these functions (Unix socket)
    Agent->>Agent: link into the process, register with the runtime
    Agent->>Agent: write a jump at each old function
    Agent-->>hgo: done, timings
    hgo-->>You: patched ... total 44ms
```

## 1. The dev build

`hgo run` builds your program with two extra flags and one extra file:

- **`-gcflags=all=-l`** turns off inlining everywhere. Otherwise a caller could hold its own inlined copy of the function you edit, and redirecting the function would miss it. Every call now goes through the function's symbol.
- **`-ldflags=-checklinkname=0`** lets the agent reach the runtime internals it needs to register new code (`runtime.firstmoduledata` and friends).
- **The agent import.** `go build -overlay` adds a file to your main package that imports `github.com/hamdiwanis/hotgraft/agent`, and a temporary copy of `go.mod` (or `go.work`) points that import at the agent source bundled inside `hgo`. Your files are never changed.

When the program starts, the agent's `init` opens a Unix socket in a private per-user folder and waits for requests.

## 2. Compile on save

`hgo` polls the `.go` files of every package the program uses from your module. When one changes, it waits one more poll for the file to stop changing (editors often write in two steps), then compiles **only that package** with `go tool compile`, against the export data of the same dependency archives your program was linked from. The `go list` information that needs is cached until the package's imports change, so a typical compile takes 30–50 ms.

## 3. Find what changed

The new object file is compared with the one the program is running, function by function. Each function is fingerprinted by its machine code and its relocations: what it calls and which globals it uses. References to per-compilation symbols (string headers, closure numbering) are fingerprinted by their content, recursively, so an edit in one function doesn't make others look changed.

The diff also decides when **not** to patch: a type whose layout changed, a global that changed size, or a new global set by init code. Those need a restart, and `hgo run` does it.

## 4. Load into the process

The agent links the changed functions into the running process with a modified copy of [goloader](https://github.com/pkujhd/goloader):

- **Symbols resolve to the program's own copies.** A patched function that reads a global, calls a helper or allocates a type uses exactly the program's global, helper and type, so state is shared.
- **What's missing is loaded too.** A new function, a closure, or a std package the program never linked is loaded from its compiled archive. Packages with `init` code are initialized once, dependencies first, as they would have been at startup.
- **New code is registered with the runtime** as an extra module, with its function table, stack maps and GC data. Stack traces, panics and `recover`, profilers and the garbage collector all work in patched code.
- **New globals are remembered.** A global created by a patch keeps one copy; later patches link to it instead of creating it again.

Code goes into a **code pool**, a 48 MiB region reserved inside the program's own binary, so it's always within direct-call range of the program's code. See [Memory and safety](memory-and-safety.md).

## 5. Redirect

The first instruction of each old function is overwritten with a jump to the new one: a 4-byte `B` on arm64, a 5-byte `JMP` on amd64. Callers keep calling the old address and land in the new code.

How the jump is written safely, while other goroutines may be running the old function, depends on the CPU and OS:

| Platform | Method |
|---|---|
| arm64 (Linux) | Stop the world, write the instruction with one atomic store, flush the instruction cache. arm64 allows changing one `B` under a running core. |
| arm64 (macOS) | Copy the page, patch the copy, and swap it over the original in one `mach_vm_remap`: on Apple silicon a page is never writable and executable at once. |
| amd64 | Stop the world, so no goroutine is paused inside the 5 bytes; write; then serialize every core before it runs again (`membarrier` on Linux, the return from the kernel on macOS and Windows). |
| Windows (both) | Make the page writable with `VirtualProtect`, stop the world only for the store, restore the protection and flush the instruction cache. |

Stopping the world parks every goroutine at a safe point, and a function's first instruction is never one, so no goroutine is ever caught halfway through the bytes being replaced. Goroutines already **inside** the old function finish on the old code, which stays in memory.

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

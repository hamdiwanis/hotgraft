# Platforms

hotgraft runs on six platforms, each tested in CI with Go 1.25, 1.26 and 1.27.

| Platform | Writing the jump |
|---|---|
| **Linux amd64** | Stop the world; `mprotect` read+write+execute, one atomic store, `membarrier(SYNC_CORE)`, back to read+execute. |
| **Linux arm64** | As amd64, with a 4-byte `B`, which arm64 allows changing under a running core. |
| **macOS arm64** (Apple silicon) | Copy the page, patch the copy, `mach_vm_remap` it over the original: pages are never writable and executable at once. |
| **macOS amd64** (Intel) | Stop the world; `mach_vm_protect` with `VM_PROT_COPY` (the code segment's maximum protection is read+execute), one atomic store, back to read+execute. |
| **Windows amd64** | `VirtualProtect` to read+write+execute; stop the world for the store; restore; `FlushInstructionCache`. |
| **Windows arm64** | As Windows amd64, with a 4-byte `B`. |

## Why amd64 stops the world

An amd64 jump is 5 bytes and may cover more than one of the old instructions. A thread paused after the first of them would resume in the middle of the jump. Stopping the world parks every goroutine at a safe point. Function prologues are never safe points, so no goroutine is paused inside the bytes being replaced. Resuming goes through the kernel, which serializes each core before it runs the new bytes (Intel's rule for cross-modifying code).

Nothing that enters the Go scheduler may run while the world is stopped. On macOS the write itself needs a Mach call, so it runs on the system stack through `runtime.asmcgocall`, the way the runtime makes its own libc calls. On Windows every system call goes through the scheduler, so the protection changes happen just before and after the stop, and only the store happens inside it.

Rosetta note: under Rosetta, the page-remap method used on Apple silicon isn't seen by the translator, which keeps running its cached translation of the old code. The in-place write is seen, which is one more reason Intel Macs use it.

## Memory for loaded code

Everywhere, loaded code goes into the [code pool](memory-and-safety.md#the-code-pool) inside the program's own BSS, so calls between the program and patched code are always direct.

| | How the pool becomes executable | Data placed near the program with |
|---|---|---|
| Linux | `mmap(MAP_FIXED)` over the pool | `mmap` with `MAP_FIXED_NOREPLACE` |
| macOS | `mach_vm_allocate(VM_FLAGS_OVERWRITE)` over the pool | `mach_vm_allocate(VM_FLAGS_FIXED)` |
| Windows | `VirtualProtect` on the pool's pages | `VirtualAlloc` at fixed addresses, in 64 KiB steps |

## Windows notes

- **Windows 10 1803 or newer**, for Unix-domain sockets, which the agent listens on.
- The socket lives in `%TEMP%\hotgraft`, which is inside your user profile and private to you.
- `hgo run` puts the program in a [job object](https://learn.microsoft.com/windows/win32/procthread/job-objects), so it ends with `hgo` even if `hgo` is killed or its console closed.
- Ctrl-C reaches both `hgo` and the program, as in any console. Windows can't send SIGTERM, so when `hgo` restarts the program it ends it directly.
- cgo packages need a C toolchain for your target, as with `go build`.

## Adding a platform

A new platform needs, in order:

1. `internal/trampoline`: writing a jump safely while goroutines run (see the table above).
2. `internal/goloader/mmap`: making the code pool executable and placing data near the program.
3. `internal/goloader/link/hostsyms.go`: reading the executable's symbol table (ELF, Mach-O and PE today).
4. `internal/goloader/objabi/tls`: the thread-local storage offset, if the loader needs one.
5. A CI runner, and the end-to-end suite passing on it.

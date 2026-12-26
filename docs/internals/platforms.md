# Platforms

hotgraft runs on six platforms, each tested in CI with Go 1.25, 1.26 and 1.27. Four of them also run the tests with the newest Go release candidate.

| Platform | Writing the jump |
|---|---|
| **Linux amd64** | Stop the world; `mprotect` read+write+execute, one atomic compare-and-swap, `membarrier(SYNC_CORE)`, back to read+execute. Loaded code is mapped read+write+execute and needs no `mprotect`. |
| **Linux arm64** | As amd64, with a 4-byte `B`, which arm64 allows changing under a running core. |
| **macOS arm64** (Apple silicon) | Copy the page, patch the copy, `mach_vm_remap` it over the original: pages are never writable and executable at once. Several jumps that have to appear at once are swapped with the world stopped. |
| **macOS amd64** (Intel) | Stop the world; `mach_vm_protect` with `VM_PROT_COPY` (the code segment's maximum protection is read+execute), one atomic compare-and-swap, back to read+execute. |
| **Windows amd64** | `VirtualProtect` to read+write+execute; stop the world for the store; restore; `FlushInstructionCache`. |
| **Windows arm64** | As Windows amd64, with a 4-byte `B`. |

## Why amd64 stops the world

An amd64 jump is 5 bytes and may cover more than one of the old instructions. A thread paused after the first of them would resume in the middle of the jump. Stopping the world parks every goroutine, but not always at a function's entry: the runtime can preempt a goroutine asynchronously at almost any instruction of a small leaf function, which has no stack-check prologue to make its first instructions unsafe points.

In a function without a stack check that has a frame, the jump goes behind the instructions that set the frame up, usually onto a single longer one. In others it can have up to 8 bytes ([why](how-it-works.md#breakpoints)).

So when the jump covers more than one instruction (the first instruction is shorter than the jump and isn't the stack check), the agent walks every goroutine's stack while the world is stopped (`runtime.forEachGRace` and `runtime.gcallers`) and writes only if none would resume inside the jump. If one would, it starts the world again and retries a millisecond later, for at least a second. These runtime functions are reached with `go:linkname`, which is why every platform needs `-ldflags=-checklinkname=0`.

All jumps of a patch are written in the same stop, those in the copies that earlier patches loaded included, so a patch doesn't take longer the more came before it. One walk of the stacks checks them all. If a goroutine is in the way of one, none is written, and all wait for the next stop: a goroutine must not find one function of a patch redirected and another not yet. The changes of the old functions' stubs that come before ([Redirect](how-it-works.md#_5-redirect)) don't show, so they are written one by one as they become possible.

Resuming goes through the kernel, which serializes each core before it runs the new bytes (Intel's rule for cross-modifying code).

Nothing that enters the Go scheduler may run while the world is stopped. On macOS the write itself needs a Mach call, so it runs on the system stack through `runtime.asmcgocall`, the way the runtime makes its own libc calls. On Windows every system call goes through the scheduler, so the protection changes happen just before and after the stop, and only the stores happen inside it.

Rosetta note: under Rosetta, the page-remap method used on Apple silicon isn't seen by the translator, which keeps running its cached translation of the old code. The in-place write is seen, which is one more reason Intel Macs use it.

## Why arm64 has no far jump

An arm64 `B` reaches 128 MiB. A jump that leads further takes five instructions and a register, and Go has no place for either: a goroutine can be preempted between any two of them, where the runtime takes the stack frame for one the function hasn't set up, and a loop near the start of the old function comes back to the middle of them. So the agent never writes one. If a new version is out of reach, the program restarts with that reason (`the program is too large to patch on arm64`), as it does when patched code calls something out of reach.

Assembly is the exception, since the runtime never preempts it. A call in new assembly that leads too far goes through a register, `R16`, as in a program that Go's linker made. macOS needs that: programs call the system through its libraries, which are 2 GiB away, and all of these calls are in assembly.

Between the code and the 48 MiB code pool, the linker puts the read-only data (embedded files, for example) and most variables. From about 80 MiB for all of that and the code, the end of the pool is out of reach, so a restart comes before the pool is full. With 128 MiB or more nothing is in reach, and every patch restarts.

## Memory for loaded code

Everywhere, loaded code goes into the [code pool](memory-and-safety.md#the-code-pool) inside the program's own BSS, so calls between the program and patched code are always direct. The pool is aligned to the system page size, which is 64 KiB on some Linux arm64 systems.

| | How the pool becomes executable | Data placed near the program with |
|---|---|---|
| Linux | `mmap(MAP_FIXED)` over the pool | `mmap` with `MAP_FIXED_NOREPLACE` |
| macOS | `mach_vm_allocate(VM_FLAGS_OVERWRITE)` over the pool | `mach_vm_allocate(VM_FLAGS_FIXED)` |
| Windows | `VirtualProtect` on the pool's pages | `VirtualAlloc` at fixed addresses, in 64 KiB steps |

On Windows the runtime also has to know that loaded code is Go code. A nil dereference is a fault that it turns into a panic, and there it does so only between the start and the end of the program's own code (`text` and `etext` of its first module); any other fault ends the program. So with each patch the agent moves that end to the end of what the pool holds. In a cgo program, C code that is linked in lies between the two. A fault in it still ends the program, with another message. Only C code that handles access violations itself would no longer get them after a patch.

## cgo

`hgo` builds without cgo on every platform: it only compiles and reads object files. The agent, which is built into your program, uses cgo only on macOS, for the Mach VM calls that make code writable and executable, so on macOS programs are built with a C compiler (the Xcode command line tools). On Linux and Windows it needs none.

## If hgo is killed

A process that is killed (`kill -9`, or by the system when memory runs out) can't clean up, so something else has to end what it started.

- **On Linux and macOS**, hgo starts a small shell script next to the first program, `sh -c 'while read -r line; ...'` in the process list. hgo tells it through a pipe which processes there are, and only hgo has the other end. When the pipe closes, hgo is gone: the script sends them `SIGTERM`, and `SIGKILL` to those that are still there after 5 seconds. If hgo ends in any other way, there is nothing left to end. The script also covers the command of `-on-patch` and the tests of `hgo test`, with the processes that they started.
- **On Windows**, the system does it: see the next section.

## Windows notes

- **Windows 10 1803 or newer**, for Unix-domain sockets, which the agent listens on.
- The socket lives in `%TEMP%\hotgraft`, which is inside your user profile and private to you.
- `hgo run` puts the program in a [job object](https://learn.microsoft.com/windows/win32/procthread/job-objects), so it ends with `hgo` even if `hgo` is killed or its console closed.
- Ctrl-C reaches both `hgo` and the program, as in any console. Windows can't send SIGTERM, so when `hgo` restarts the program it ends it directly.
- cgo packages need a C toolchain for your target, as with `go build`. The agent itself doesn't use cgo on Windows.

## Debuggers

The agent sees a debugger's breakpoints by reading its own code, which works alike everywhere. The write that could overwrite one compares it once more, except on macOS on arm64, where a whole page is swapped and a gap of a few microseconds is left. `hgo` looks for an attached debugger when the agent doesn't answer: `TracerPid` in `/proc/PID/status` on Linux, the `P_TRACED` flag that `sysctl kern.proc.pid` reports on macOS, and `CheckRemoteDebuggerPresent` on Windows. The end-to-end tests with Delve have run on Linux amd64 only.

[Debug information for patched functions](how-it-works.md#debug-information) is for Linux only. On arm64 the files are compared with the linker's, but no debugger has read them yet.

macOS and Windows would need a change in Delve first: version 1.28.0 reads the debug information of loaded libraries on Linux only. On macOS it asks `debugserver` for the list of images just to find the program's own file, and on Windows it closes the handle of each DLL that the system reports. If it read them, hgo could write the same debug information into a Mach-O or PE file, and what is left is to have it reported: by dyld (`dyld_all_image_infos`), or by Windows when the program loads a DLL. Changing the file of the running program is no way around that, since Delve reads it only once.

## Adding a platform

A new platform needs, in order:

1. `internal/trampoline`: writing a jump safely while goroutines run (see the table above).
2. `internal/goloader/mmap`: making the code pool executable and placing data near the program.
3. `internal/goloader/link/hostsyms.go`: reading the executable's symbol table (ELF, Mach-O and PE today).
4. `internal/goloader/objabi/tls`: the thread-local storage offset, if the loader needs one.
5. A CI runner, and the end-to-end suite passing on it.

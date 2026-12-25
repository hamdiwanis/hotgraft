# Memory and safety

## The code pool

Loaded code must sit within direct-call range of the program's code: ±128 MiB for an arm64 `BL`, ±2 GiB for an amd64 `CALL`. Far calls would need extra instructions, and those break Go's assumptions about preemption and stack growth. If a call of loaded code, or the jump to it, would still be out of range, the patch fails and the agent asks for a restart; it never falls back to a stub. On arm64 that happens in programs with about 80 MiB or more of code, embedded files and large variables ([why](platforms.md#why-arm64-has-no-far-jump)).

So the agent reserves a **48 MiB array in the program's own BSS**. It costs no file size and no memory until used, and the linker places it after the code, the read-only data and most variables. On first use its pages are replaced with memory that can be made executable. The pool is carved in units of the system page size, at least 16 KiB (64 KiB on Linux arm64 systems with 64 KiB pages). A typical patch takes one 16 KiB page, which gives **about 3,000 patches per run**.

When the pool fills, the agent refuses the patch and asks for a restart; `hgo run` restarts the program and the pool starts empty again.

## Why old code is never freed

A loaded module could only be freed once nothing uses its code or data any more:

- no goroutine is running in it or will return into it,
- no closure or method value it created is stored anywhere,
- no string, type or itab it holds is referenced from the heap.

The Go garbage collector doesn't track memory outside its heap, so proving all that would mean scanning every stack, global and heap object ourselves. A mistake would crash the program much later, far from its cause. For a development tool, a bounded pool and an automatic restart are the safer trade.

## Running code is never hurt

- A goroutine inside an old function when it is patched keeps running the old code, which stays valid.
- The jump is written with the world stopped (or, on Apple silicon, by swapping the whole page atomically), so no goroutine is ever caught in a half-written instruction.
- A stopped goroutine isn't always at a function's entry: the runtime can preempt a small leaf function between its first instructions. When a jump covers more than one old instruction, the agent checks every goroutine's stack with the world stopped and writes only if none would resume inside the jump, retrying for at least a second. If the old function loops back into those bytes, no goroutine may be in it at all.
- A goroutine stopped just before it enters an old function finishes that call in the old version if the new one uses arguments the old one ignored ([how](how-it-works.md#_5-redirect)).
- Nothing is written over a debugger's breakpoint. The agent compares the bytes a jump replaces with the program's file, or with the jump it wrote there itself, and refuses the patch if they differ ([why](how-it-works.md#breakpoints)).
- Old code never gives the address of a variable on its stack to a new version of a function that keeps it. The patch takes effect in a stop of the world in which no goroutine is in such code, or the program restarts ([how](how-it-works.md#_3-find-what-changed)).
- A closure that exists already runs new code only if that captures the same variables in the same places.
- A function whose signature changed is never redirected, so no call finds its arguments in the wrong place. The change is patched only if nothing can call the old version any more ([how](signatures.md)).
- A patch is applied whole or not at all, with all packages of the save: everything is loaded first, every redirect is checked, and then all are written in the same stop of the world ([how](how-it-works.md#_4-load-into-the-process)). If the system refuses one of the writes, those before it are undone.
- If the program file on disk is no longer the running program, or has no symbol table, the agent refuses to patch instead of resolving symbols to wrong addresses.
- Patched code is registered with the runtime before any jump points to it, so the GC and stack unwinder know about it before it can run.

The tests check this under load: 20,000 redirects while 8 goroutines call the function and the GC runs constantly, 40 consecutive patches of a hot function, 2,000 redirects of a frameless leaf function while goroutines spin on it, and hundreds of redirects between versions that use different arguments. See [Testing](../project/testing.md).

## The agent's socket

Anyone who can connect to the agent can load code into your program. The socket therefore lives in a folder only you can open:

- `$XDG_RUNTIME_DIR/hotgraft` when that's set to an existing folder of yours (Linux desktop and SSH sessions set it, private to you), otherwise
- `hotgraft-<uid>` in the temp directory, or `%TEMP%\hotgraft` on Windows, where the temp directory is already inside your profile.

On Linux and macOS the agent creates the folder with mode `0700` and refuses to listen if it already exists with the wrong owner, as a symlink, or open to other users. The socket itself is mode `0600`. `hgo` makes the same check before connecting, and removes the socket when the program exits. Sockets that killed programs left behind are removed by the next `hgo run`. The file that a crash is written to is in the same folder, mode `0600`, and removed in the same way.

So is the socket on which `hgo run` listens for `hgo restart`. All that it takes is a request to say what hgo runs, and one to build and start it again: no command, path or argument.

## Development only

Dev builds run without inlining, which makes them slower than release builds, and they let the agent load code. Don't ship them, and don't run the agent in production. A program that imports the agent can switch it off with `HOTGRAFT=off`.

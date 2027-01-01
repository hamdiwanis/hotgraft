# Memory and safety

## The code pool

Loaded code must sit within direct-call range of the program's code: ±128 MiB for an arm64 `BL`, ±2 GiB for an amd64 `CALL`. Far calls would need extra instructions, and those break Go's assumptions about preemption and stack growth. If a call of loaded code, or the jump to it, would still be out of range, the patch fails and the agent asks for a restart; it never falls back to a stub, except in assembly on arm64. On arm64 that happens in programs with about 80 MiB or more of code, embedded files and large variables ([why](platforms.md#why-arm64-has-no-far-jump)).

So the agent reserves a **48 MiB array in the program's own BSS**. It costs no file size and no memory until used, and the linker places it after the code, the read-only data and most variables. On first use its pages are replaced with memory that can be made executable. The pool is carved in units of the system page size, at least 16 KiB (64 KiB on Linux arm64 systems with 64 KiB pages). A typical patch takes one 16 KiB page, which gives **about 3,000 patches per run**.

On amd64, some pages near its end are for the second jumps of [small functions](how-it-works.md#breakpoints) that have to be at certain addresses. They are reused, so more patches of the same function take no more of them.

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

The tests check this under load: 20,000 redirects while 8 goroutines call the function and the GC runs constantly, 40 consecutive patches of a hot function, 2,000 redirects of a frameless leaf function while goroutines spin on it, hundreds of redirects between versions that use different arguments, and hundreds of new values for a string and a slice that goroutines read in a loop. See [Testing](../project/testing.md).

## Writing a variable

A variable that gets a new [initial value](../guide/what-patches-live.md#new-initial-values) is written as plain memory while the world is stopped, in the same stop as the jumps of the save and after the last of them. If a jump could not be written, no variable is touched. Before the first jump, the agent has to know of every variable of the save, in all its packages, that the program did not change it, that no goroutine is halfway through reading it, and that the garbage collector finds everything afterwards.

**The program did not change it.** With the world stopped, the agent compares the variable, and all the compiler-made data it reaches, with the old value: the one in the binary, or the one of the last patch. The addresses of objects that are written in place are found this way as well, and count as part of the variable in what follows. It follows a pointer only into data of the binary or of the module that this value came from, so whatever the program may have put there is never followed. If anything differs, the program restarts.

**No goroutine has half of it.** A string is a pointer and a length, which code loads one after the other. At a call, a goroutine has either loaded all of them or none: the compiler ties each load to a state of memory, and a call makes a new one. So only a goroutine that was stopped between two arbitrary instructions can have half, that is, one that the runtime preempted asynchronously, or one in a system call. To load the other half it needs the variable's address:

- The function it stopped in names the variable. Then the address is in its code, in an instruction relative to the program counter on amd64, or in an `ADRP` and the instruction after it on arm64. The agent reads the code of that function.
- Or it was given a pointer, which its code doesn't show. Then the address is in a register or in its stack frame. Asynchronous preemption saves the registers on the goroutine's stack, so the agent looks through the stack for an address in the variable.

If either is so, the agent starts the world and tries again, for at least a second, and then restarts the program. Functions further up the stack stopped at a call, so they don't matter. (On arm64 a debugger's breakpoint can hide the instruction, so a function with one counts as if it named every variable.) The runtime and `reflect` are never preempted asynchronously, but the runtime's map code can stop at a call while it hashes or compares a key it has the address of; goroutines in it are treated like the others.

**No code relies on more than there is.** A loop over a slice by index that has checked its length would run past the end of a shorter one. That would be a panic that a fresh build doesn't have. If something in the value gets shorter, a pointer becomes `nil` or an interface gets another type, no goroutine may be in a function that names the variable, however far up the stack, and `hgo` restarts if the source takes a pointer to the variable, or if it is in an object that the variable only points to. A plain number that such a loop uses as its bound is not recognised; it is the same as a constant in a function body that is patched while a caller goes on with the old one.

**No old code starts later that the value isn't made for.** Whoever calls a function with a jump gets the new version, which fits the new values. Three kinds of old code have no jump. A function whose signature changed is only reached by its callers, so the values are written in a stop in which no goroutine is in one of those ([how](signatures.md#how-hgo-checks-it)). Functions that are gone from the source, and closures that keep their old code, may be called at any time by whoever has them. hgo remembers which variables they name, over all patches, and restarts if one of those gets shorter.

**The garbage collector** is stopped as well, also in the middle of marking. The write needs no write barrier, because nothing the variable pointed to or points to now lives in the heap alone: it is data of the binary or of a module, and modules are never freed. A [computed value](../guide/what-patches-live.md#computed-values) is in the heap. The new one is in the variable when the next marking starts, so that is found. The old one could be lost to a marking that is under way, if a goroutine has loaded it from a variable that the marking has not come to. So such values are only written while the garbage collector is not marking: the agent waits for the end of that before it stops the world.

## The agent's socket

Anyone who can connect to the agent can load code into your program. The socket therefore lives in a folder only you can open:

- `$XDG_RUNTIME_DIR/hotgraft` when that's set to an existing folder of yours (Linux desktop and SSH sessions set it, private to you), otherwise
- `hotgraft-<uid>` in the temp directory, or `%TEMP%\hotgraft` on Windows, where the temp directory is already inside your profile.

On Linux and macOS the agent creates the folder with mode `0700` and refuses to listen if it already exists with the wrong owner, as a symlink, or open to other users. The socket itself is mode `0600`. `hgo` makes the same check before connecting, and removes the socket when the program exits. Sockets that killed programs left behind are removed by the next `hgo run`. The file that a crash is written to is in the same folder, mode `0600`, and removed in the same way.

So is the socket on which `hgo run` listens for `hgo restart`. All that it takes is a request to say what hgo runs, and one to build and start it again: no command, path or argument.

## Development only

Dev builds run without inlining, which makes them slower than release builds, and they let the agent load code. Don't ship them, and don't run the agent in production. A program that imports the agent can switch it off with `HOTGRAFT=off`.

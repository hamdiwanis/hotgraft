# Platforms

| Platform | Status | Writing the jump |
|---|---|---|
| macOS arm64 (Apple silicon) | supported, CI | copy the page, patch the copy, `mach_vm_remap` it over the original: pages are never writable and executable at once |
| macOS amd64 (Intel) | supported, CI on `macos-15-intel`; tested locally under Rosetta | stop the world; `mach_vm_protect` with `VM_PROT_COPY` (the code segment's maximum protection is read+execute), one atomic 8-byte store, back to read+execute |
| Linux amd64 | supported, CI | stop the world; `mprotect` read+write+execute, one atomic store, `membarrier(SYNC_CORE)` |
| Linux arm64 | supported, CI | as amd64; one `B` instruction, which arm64 allows changing under a running core |
| Windows | not yet | see below |

## Why amd64 stops the world

An amd64 jump is 5 bytes and may cover more than one of the old instructions. A thread paused after the first of them would resume in the middle of the jump. Stopping the world parks every goroutine at a safe point. Function prologues are never safe points, so no goroutine is paused inside the bytes being replaced. Resuming goes through the kernel, which serializes each core before it runs the new bytes (Intel's rule for cross-modifying code).

On macOS the write has to happen while the world is stopped. An ordinary cgo call talks to the scheduler, which isn't allowed then, so the write runs on the system stack through `runtime.asmcgocall`, the way the runtime makes its own libc calls.

Rosetta note: under Rosetta the page-remap method used on Apple silicon is not seen by the translator, which keeps running its cached translation of the old code. The in-place write is seen, which is one more reason amd64 uses it.

## Windows: what it would take

The design carries over, but each platform layer needs a Windows version:

1. **Code pool.** The pool is reserved in the binary's BSS. On Windows, `VirtualProtect` it to `PAGE_EXECUTE_READWRITE` after first use. There's no remapping, but Windows doesn't enforce W^X on ordinary processes.
2. **Writing the jump.** Stop the world, `VirtualProtect` to `PAGE_EXECUTE_READWRITE`, store atomically, restore, then `FlushInstructionCache`.
3. **Host symbols.** Read with `debug/pe` instead of ELF or Mach-O.
4. **Agent socket.** Go supports AF_UNIX on Windows 10 and later, so this may work as it is. A named pipe is the fallback.
5. **Loader.** goloader upstream supported Windows. hotgraft removed those files with the other unsupported platforms, and they'd need restoring and updating to Go 1.25+. PE relocations and TLS access differ from ELF.
6. **hgo run.** Process groups and Ctrl-C (`CTRL_BREAK_EVENT`) instead of SIGINT and SIGTERM, plus `.exe` names.
7. **CI.** `windows-latest` and `windows-11-arm` runners.

This is the largest piece of platform work left. The rest of hotgraft (diff, build, e2e harness) is platform-neutral.

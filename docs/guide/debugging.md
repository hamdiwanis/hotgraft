# Debugging

Panics, stack traces and profiles work on a patched program as on any other: they show the right function, file and line. A debugger can attach too, and saving files meanwhile is safe. It just can't see into patched code yet. This page is about [Delve](https://github.com/go-delve/delve), which the editors use.

## Attach

Start the program with `-debug`, so that the debugger finds every variable:

```sh
hgo run -debug ./cmd/server
```

hgo prints the process id. Attach to it in another terminal:

```console
hgo ● watching ./cmd/server · 3 packages · pid 4785
$ dlv attach 4785
```

When you leave Delve, it asks whether to kill the process. Answer `n` to keep the program running.

In an editor, use its way to attach to a local process, with the same id. For VS Code that is this configuration in `launch.json`:

```json
{
  "name": "Attach to hgo",
  "type": "go",
  "request": "attach",
  "mode": "local",
  "processId": 4785
}
```

If a save needs a restart, hgo ends the program that the debugger is attached to, and starts a new one with another process id. Attach again.

Many Linux systems let a debugger attach only to its own child processes (Delve says `Could not attach to pid`). Run `dlv` as root, or allow it until the next boot with `sudo sysctl kernel.yama.ptrace_scope=0`. A container needs `--cap-add=SYS_PTRACE`.

### `-debug`

By default hgo builds with the compiler's optimizations, and optimized code doesn't keep every variable: some are missing in a debugger, or have an old value. `-debug` turns the optimizations off, for the whole program and for every patch. The program is slower that way, and everything patches as it does without the flag. `-gcflags='all=-N -l'`, on the command line or in `GOFLAGS`, does the same.

## What works on a patched program

| | |
|---|---|
| Breakpoints, stepping and variables in functions that weren't patched | Work. |
| Breakpoints in a patched function | Not hit. The debugger knows only the old code, which new calls no longer run. One on a small function itself may stop at its first line, in the old code. |
| Stepping over a call of a patched function | Works. Stepping into it goes over it. Stepping out, into a patched function, stops at an address without source. |
| Stack traces in the debugger | A patched function is an address without a name. The functions above and below it are right. |
| Variables of a patched function | Not available. |
| Panics, `runtime.Stack`, logs with line numbers, CPU profiles, execution traces | Work, with the names and lines of the new code. |

To debug a function you have patched, restart `hgo`: a fresh build has no patched functions.

## Save while debugging

- **The program stands at a breakpoint.** The agent that applies a patch is part of the program, so hgo waits until the program goes on: `waiting for the debugger to continue the program`. Ctrl-C in hgo still ends both.
- **A breakpoint is where the jump to the new code goes.** hgo refuses the save and keeps the program running:

  ```console
  hgo ✗ not patched: a debugger has a breakpoint at the start of main.total
        clear it and save again
  ```

  Nothing of the save is applied, also if only one of its functions has such a breakpoint. Clear the breakpoint, let the program go on, and save again. The refused edits are not lost: they are applied with the next save. This is rare. The breakpoint of most functions lies behind the jump, and doesn't matter.

An editor that reads the [events](cli.md#json) of `hgo run -json` gets `waiting_for_debugger` for the first and `refused` for the second. The command of `-on-patch` runs for neither, only when the save is live.

[How it works](../internals/how-it-works.md#breakpoints) has the reasons.

## Functions without a frame

One case is not safe, on amd64 only. A function that is small, calls nothing and keeps nothing on the stack has no stack frame. If it is patched already, and you **then** set a breakpoint on its second line or a later one, the breakpoint can fall inside the jump. The next call of the function crashes the program, and hotgraft can't see it coming: the debugger writes to the program behind its back.

- Use `-debug`. Without optimizations nearly every function has a frame.
- Or set the breakpoint in the function that calls it. The debugger wouldn't stop in the patched one anyway.
- Or set it before you edit the function. hgo then refuses the patch instead.

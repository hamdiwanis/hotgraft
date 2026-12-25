# Debugging

Panics, stack traces and profiles work on a patched program as on any other: they show the right function, file and line. A debugger can attach too, and saving files meanwhile is safe. On Linux it also sees into patched functions: breakpoints, stepping and variables work in them. This page is about [Delve](https://github.com/go-delve/delve), which the editors use, as it is: it needs no plugin and no change.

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

On Linux, `-debug` also tells the debugger about each patch. That takes a few hundredths of a second after a save is live (0.2 seconds for a program of 40 MB), a copy of the debug information of your packages in the temporary folder, and memory in hgo, not in the program.

If hgo can't do it, it says so in one line that begins with `a debugger won't see patched code`. The patch is live all the same. With `until the program restarts` in that line, a debugger that attaches from then on doesn't see any of your packages: hgo hides them, since what it would show is not kept up to date.

With `-o` the program is built without it: hgo has to change the program's file for that, and leaves yours alone.

## What works on a patched program

### On Linux, with `-debug`

| | |
|---|---|
| Breakpoints, stepping, parameters and variables | Work, in patched functions as in all others, also in new functions, types and packages. |
| Line numbers | Those of the file as you saved it, also in functions that weren't patched, but moved because of lines added above them. |
| Stack traces in the debugger | Right. |
| Expressions, `call` | Use the new code, types and constants. |
| Panics, `runtime.Stack`, logs with line numbers, CPU profiles, execution traces | Work, with the names and lines of the new code. A function that wasn't patched has [the lines it was compiled with](what-patches-live.md#line-numbers). |

A goroutine that is still in the old version of a function, such as a loop that never returns, shows up as `main.loop·replaced`, without lines and variables. The file doesn't have that code any more, so hgo has the debugger show nothing instead of something wrong.

Delve warns `listing may not match stale executable`, since your files are newer than the program. The lines do match. Only while hgo says `the old program goes on`, after a build for a restart failed, the program and the debugger have the code from before that save.

It works the same for programs with and without cgo. Tested with Delve 1.28.0. Run Delve where the program runs, for a container inside it: it reads files that hgo keeps in its temporary folder there.

gdb is another matter. It does not find your packages in a program started with `-debug` on Linux. Without the flag it does, except for patched functions.

### On macOS and Windows, or without `-debug`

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

Delve reads what is new each time the program stops, so you can go on without attaching again. But it keeps all that it has read before. That has consequences, and hgo tells you when one matters:

- **Breakpoints in a function that you edit stay in the old code.** New calls don't stop there, although the debugger, or the editor, goes on to show the breakpoint. Remove it and set it again:

  ```console
  hgo ✓ patched main.total · 141ms
        breakpoints in the old code of main.total: remove them and set them again
  ```

- **Lines that moved.** When you add or remove lines, the functions below them get their new line numbers. But Delve also goes on to find them at the old ones, so a breakpoint that you set there by file and line can end up in a second place too, or in a wrong one. After `lines moved in main.go: attach the debugger again before you set breakpoints there by line`, do that: detach and attach.
- **Constants.** `the debugger has the old value of main.limit: attach it again` means what it says. The program itself uses the new value.
- **After dozens of saves** there can be no room to describe a function once more: `the debugger has old lines for main.total: attach it again`.

After attaching again, nothing of this is left.

Two more things can happen, on every system:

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
- Or set the breakpoint in the function that calls it. Without `-debug`, the debugger wouldn't stop in the patched one anyway.
- Or set it before you edit the function. hgo then refuses the patch instead.

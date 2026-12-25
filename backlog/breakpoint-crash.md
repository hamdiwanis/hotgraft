# A breakpoint set after a patch can crash the program (amd64, without -debug)

A small function that calls nothing and keeps nothing on the stack has no frame. If it is patched already and a breakpoint is **then** set on its second line or later, the breakpoint can fall inside the jump to the new code. The next call crashes the program.

It is rare, and [documented](../docs/guide/debugging.md#functions-without-a-frame). `-debug` avoids it.

- [ ] Look for a way to prevent it or to detect it in time. The debugger writes the breakpoint without the program knowing.

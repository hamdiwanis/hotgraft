# amd64: the first patch of some functions may wait or restart

Before a function is redirected, the last jump of its stack-growth stub is changed too ([why](../docs/internals/how-it-works.md)). On amd64 about 3 in 32 of the program's functions have no room behind them for the longer jump. The agent then waits until no goroutine is in the stub. If the function is called without a pause, its first patch can take longer, or restart the program.

This is about speed and restarts, not safety.

- [ ] Find another place for the jump, or another way to keep goroutines out of the stub
- [ ] Test it with a function that is called all the time

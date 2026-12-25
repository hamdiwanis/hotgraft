# The program goes on running if hgo is killed (Linux, macOS)

If `hgo` ends by `SIGKILL`, the program it started keeps running and may keep its port. On Windows a job object ends it. Elsewhere `bindToHgo` in `cmd/hgo/proc_other.go` does nothing.

- [ ] Linux and macOS: the program ends when hgo is gone. The agent in the program could notice that, for example by a pipe that closes.
- [ ] The same for what `hgo test` and `-on-patch` start, as far as possible
- [ ] A test that kills hgo

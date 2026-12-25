# Fewer restarts for closures that call generic functions

An edit to a closure that calls a generic function often restarts the program, where a similar closure without one patches live.

- [ ] Collect small examples, and find the reason hgo gives for each
- [ ] Patch those live that can be proven safe
- [ ] Add them to the end-to-end tests, and update `docs/guide/what-patches-live.md`

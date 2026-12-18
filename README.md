# hotgraft

Save a Go file and the running process swaps in the new function bodies in under a second, keeping all in-memory state.

> **Status: pre-alpha prototype.** This is a feasibility spike. Nothing here works yet, and the API, CLI and scope will change.

## What it is meant to do

- Watch your Go sources while your program runs.
- On save, compile only the changed function bodies and graft them into the live process.
- Keep every goroutine, global and heap object as it was: no restart.

Scope for the first version is function bodies only (no type, signature or global changes), on Linux (amd64, arm64) and macOS. It is a development tool, not a production hotfix mechanism.

## Plan

See [docs/prototype-plan.md](docs/prototype-plan.md).

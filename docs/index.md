---
hide:
  - navigation
  - toc
---

<div class="hg-hero" markdown>

![hotgraft](assets/logo.svg)

<p class="hg-tagline"><strong>Hot reload for Go.</strong> Save a file and your running program picks up the new code in about 50 ms, with every goroutine, connection and in-memory value still in place.</p>

[Get started](getting-started.md){ .md-button .md-button--primary }
[How it works](internals/how-it-works.md){ .md-button }

</div>

```console
$ hgo run ./cmd/server
hgo: building /src/myapp/cmd/server
hgo: watching /src/myapp/cmd/server, 5 package(s) (pid 41210)
                                                    # edit a handler, save
patched main.(*Server).hello: compile 36ms, cached, diff 1ms, apply 5ms, total 44ms, code pool 16 KiB
hgo: 1 function(s) live in 44ms
```

Restart-on-save tools rebuild and restart your program on every change. That's simple, but each restart throws away what the program had built up: caches, sessions, open connections, a game's world, the state you clicked through to reach a bug. **hotgraft patches the running process instead.** It compiles only the package you changed, loads the new function bodies into the program, and points the old functions at them.

<div class="grid cards" markdown>

-   :material-lightning-bolt:{ .lg .middle } **Fast**

    ---

    Typical patches land in 40–100 ms: one package compile, a function-level diff and a few milliseconds to load.

-   :material-database-check:{ .lg .middle } **State survives**

    ---

    Same process, same PID. Goroutines, sockets, caches and globals carry on; only the code changes.

-   :material-cog-off:{ .lg .middle } **Zero setup**

    ---

    `hgo run ./cmd/app` instead of `go run`. Your files, `go.mod` and `go.work` are never touched.

-   :material-restart:{ .lg .middle } **Never worse than a restart**

    ---

    Changes that can't be patched (a struct's layout, a computed global) restart the program automatically.

-   :material-code-braces:{ .lg .middle } **Real Go**

    ---

    Methods, closures, generics, constants, new functions, new imports, new globals, and code in any package of your module or workspace.

-   :material-monitor-multiple:{ .lg .middle } **Cross-platform**

    ---

    Linux, macOS and Windows on amd64 and arm64, with Go 1.25, 1.26 and 1.27. Tested in CI on every combination.

</div>

## Install

```sh
go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest
```

Then, in your module:

```sh
hgo run ./cmd/yourapp [args...]
```

Edit, save, and watch the change appear in the running program. Continue with [Getting started](getting-started.md).

!!! warning "Development only"
    hotgraft is alpha software for the edit-and-run loop. Dev builds turn inlining off and patched code is never freed. Don't point it at production processes.

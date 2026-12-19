# Command reference

## `hgo run`

```
hgo run [flags] PKG [ARGS...]
```

Builds `PKG` in dev mode, runs it with `ARGS`, and patches it on every save until you stop it.

| Flag | Default | Meaning |
|---|---|---|
| `-go CMD` | `go` | Go command to build and patch with. Use it to pick a toolchain, e.g. `-go go1.26.12`. |
| `-tags LIST` | | Build tags, as for `go build`. |
| `-ldflags FLAGS` | | Extra linker flags, e.g. `-X main.version=dev`. |
| `-poll DURATION` | `20ms` | How often to look for saved files. |
| `-race` | | Refused: race-instrumented code can't be patched. |

### Output

```console
hgo: building /src/app/cmd/server
hgo: watching /src/app/cmd/server, 5 package(s) (pid 41210)
patched main.(*Server).hello: compile 36ms, cached, diff 1ms, apply 5ms, total 44ms, code pool 16 KiB
hgo: 1 function(s) live in 44ms
```

| Part | Meaning |
|---|---|
| `compile` | Time to compile the changed package. `cached` means its dependency information was reused. |
| `diff` | Time to compare the new object code with the running code. |
| `apply` | Time the agent took to load the code and redirect the functions. |
| `code pool` | Memory used so far for patched code (48 MiB available, about 16 KiB per patch). |
| `new:` | Functions that didn't exist before, loaded with the patch. |
| `loaded code from:` | Packages the program had never linked, loaded for this patch. |

Other messages:

| Message | Meaning |
|---|---|
| `saved, no function bodies changed` | The save changed nothing compiled (a comment, formatting). |
| `type changed (not supported): T` | Restarting: a type's layout changed. |
| `new global set by init (not supported yet): V` | Restarting: a new global with a computed value. |
| `... uses cgo, which cannot be patched` | Restarting: the package uses cgo. |
| `restarting (state is lost)` | hgo is rebuilding and restarting the program. |

## `hgo patch`

```
hgo patch -pid PID -funcs FUNCS [-go CMD] PKG
```

Patches a running program once. The program must import `github.com/hamdiwanis/hotgraft/agent` and be built with `-gcflags=all=-l -ldflags=-checklinkname=0`, by the same toolchain.

| Flag | Meaning |
|---|---|
| `-pid PID` | Process to patch. |
| `-funcs LIST` | Comma-separated functions to patch, e.g. `main.render,main.(*Server).hello`. |
| `-go CMD` | Go command; must be the toolchain the program was built with. |

## `hgo version`

Prints the version of `hgo`.

## Environment variables

| Variable | Read by | Effect |
|---|---|---|
| `HOTGRAFT=off` | agent | The agent doesn't start. The program runs normally and can't be patched. |
| `HOTGRAFT_VERBOSE=1` | hgo | Print the agent's step-by-step timings for each patch. |
| `HOTGRAFT_NO_INIT=1` | agent | Restart instead of running the `init` code of packages a patch brings in. |
| `HOTGRAFT_POOL_LIMIT=N` | agent | Use only `N` bytes of the code pool (for testing what happens when it fills). |
| `XDG_RUNTIME_DIR` | both | When set, the agent's socket lives in `$XDG_RUNTIME_DIR/hotgraft`; otherwise in `hotgraft-<uid>` under the temp directory (`%TEMP%\hotgraft` on Windows). |

## Files

| Path | Contents |
|---|---|
| User cache dir`/hotgraft/` | Extracted agent source and per-package compile caches. Safe to delete. |
| `$XDG_RUNTIME_DIR/hotgraft/`, `$TMPDIR/hotgraft-<uid>/` or `%TEMP%\hotgraft\` | One socket per running program, `<pid>.sock`. Private to you. |

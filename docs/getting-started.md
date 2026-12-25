# Getting started

## Requirements

| | Supported |
|---|---|
| Go | 1.25, 1.26, 1.27 (and the 1.28 release candidate) |
| Linux | amd64 and arm64 |
| macOS | Apple silicon (arm64) and Intel (amd64) |
| Windows | 10 (1803) or newer, amd64 and arm64 |

The program is built and patched with the same Go toolchain, so `hgo` uses whatever `go` is on your `PATH` unless you pass `-go`.

`hgo` itself needs no C compiler. On macOS the agent it adds to your program uses cgo, so programs are built with a C compiler there (the Xcode command line tools).

## Install

```sh
go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest
hgo version
```

`hgo` is a single binary. It carries the agent's source inside it, so there's nothing else to install or add to your project.

## Your first hot patch

The repository has a small terminal demo, a coloured Game of Life:

```sh
git clone https://github.com/hamdiwanis/hotgraft
cd hotgraft
hgo run ./examples/life
```

While it runs, open `examples/life/main.go` and switch the rule to HighLife, where a dead cell is also born with 6 neighbours:

```go
func Rule(alive bool, n int) bool {
	if alive {
		return n == 2 || n == 3
	}
	return n == 3 || n == 6 // was: n == 3
}
```

Save. Within about 50 ms the new rule takes over, and the board carries on from the same generation. Try `Glyph` or `Title` too.

## Use it on your project

Replace `go run` with `hgo run`:

```sh
cd your/module
hgo run ./cmd/server -addr :8080
```

The package is a directory or an import path; everything after it is passed to your program. hgo:

1. builds a dev binary with inlining off and its agent added (through `go build -overlay` and a temporary copy of `go.mod`, or a generated `go.work`),
2. starts it and waits for the agent to listen,
3. watches every package of your module (or workspace) that the program uses,
4. on each save, compiles the changed packages, works out which functions changed, and patches them into the running process.

Here it is on `examples/server`, the repository's small HTTP service. The greeting is changed twice while a curl loop calls the server; each save is live in under 50 ms, and the visit count keeps climbing because it's still the same process:

![Changing a greeting in main.go and saving: hgo patches the running server in 47 ms and 39 ms, the responses change while the visit count keeps climbing](/demo.gif)

Each patch prints one line with its timing. When a change can't be patched, hgo says why and restarts the program:

```console
hgo ✓ patched main.(*Server).hello · 44ms
hgo ↻ restarting (state is lost)
      type changed: main.Config
hgo › building ./cmd/server
hgo ● watching ./cmd/server · 5 packages · pid 41388
```

Compile errors are shown and the program keeps running the last good code. Add `-v` to see where the time goes. When you stop it, hgo exits with the program's exit code.

## Patch a program you started yourself

`hgo run` is the usual way. If you need to start the program another way (a debugger, a container, a supervisor), import the agent and build with the dev flags:

```go
import _ "github.com/hamdiwanis/hotgraft/agent"
```

```sh
go build -gcflags=all=-l -ldflags=-checklinkname=0 -o app ./cmd/app
./app &
hgo patch -pid $! -funcs main.handler ./cmd/app      # after an edit
```

`hgo patch` compiles the package, patches the functions you name and exits. The first time, it can't work out what changed by itself, because it has no record of the code the program started with. It keeps the object of each patch, so later runs against the same process can leave out `-funcs`. `hgo run` keeps that record from the start, restarts when needed and handles several packages, which is why it is the usual way.

`hgo patch` has to run where the program runs: the same machine, and for a program in a container, inside that container. For containers, `hgo run` inside is [simpler](guide/projects.md#containers).

## Next steps

- [What patches live](guide/what-patches-live.md): which edits patch and which restart.
- [Real projects](guide/projects.md): workspaces, build tags, `-ldflags`, cgo and embedded files.
- [Command reference](guide/cli.md): every flag and environment variable.

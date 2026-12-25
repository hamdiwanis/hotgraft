# hotgraft for VS Code

Runs your Go program under [hotgraft](https://hamdiwanis.github.io/hotgraft/)'s `hgo run` and shows what happens to each save: patched into the running program, restarted and why, or a compile error in the Problems view.

The extension is new and in no marketplace. [Package it from this folder](#install) to use it.

## Requirements

- `hgo` with `hgo run -json`. Version 0.5.0 doesn't have it yet; build it from a checkout with `go install ./cmd/hgo` until the next release.
- A Go version that [hotgraft supports](https://hamdiwanis.github.io/hotgraft/getting-started#requirements).
- VS Code 1.82 or newer.

## Commands

| Command | |
|---|---|
| **hotgraft: Start hgo** | Runs the main package in the folder of the open file or in the workspace folder. If neither has one, it looks in the whole workspace. It asks if there are several. |
| **hotgraft: Stop hgo** | Stops the program and hgo. A second time, it doesn't wait for the program. |
| **hotgraft: Restart hgo** | Stops and starts the same package, with the settings as they are now. The program's state is lost. To start only the program again, run `hgo restart` in a terminal: the old one then goes on until the new one is built. |
| **hotgraft: Show Output** | What hgo and the program print. A click on the status bar item does the same. |

## Settings

| Setting | Default | |
|---|---|---|
| `hotgraft.hgoPath` | `hgo` | The hgo command. A name without a folder is looked up in `PATH`, then where `go install` puts it. |
| `hotgraft.hgoArgs` | `[]` | [Flags for `hgo run`](https://hamdiwanis.github.io/hotgraft/guide/cli#hgo-run), such as `["-tags", "dev"]`. |
| `hotgraft.programArgs` | `[]` | Arguments for the program. |
| `hotgraft.env` | `{}` | Environment variables for hgo and the program. `null` removes one. |
| `hotgraft.startOnOpen` | `false` | Start hgo when the workspace is opened. |

Each argument is an item of its own and arrives as it is: no shell reads them, so quotes, `$HOME` and `*` mean nothing. The program runs in the workspace folder.

## Status bar

| | |
|---|---|
| `building ./cmd/server` | The program is being built. |
| `watching ./cmd/server` | It runs, and hgo waits for a save. |
| `patched store.Name · 31 ms` | The save is live: the functions and variables, and the time from save to live code. |
| `patched, but the old code still runs: main.loop` | The function was in the middle of a call, which goes on: a loop, or something slow. The next call runs the new code. If there is none, as for `main`, restart. |
| `patched, but only called at startup: main.routes` | The program called the function when it started, and nothing calls it again. Restart, or have [`reload.OnPatch`](https://hamdiwanis.github.io/hotgraft/guide/what-patches-live#what-was-made-at-startup) call it after each patch. |
| `saved, nothing to patch` | The save changed no code. |
| `restarting: type changed: store.Pair` | The change needs a restart, and why. After it, `restarted:` with the reason stays until the next save. |
| `compile error`, `error: …` | A program that was running keeps running the last good code. |
| `crashed: panic: boom` | No program runs. Save the fix, and hgo starts it again. |
| `waiting for the debugger to go on` | The program stands at a breakpoint. The save is patched when it goes on. |
| `not patched: breakpoint in store.Name` | A debugger has a breakpoint where hgo has to write. Clear it and save again. |
| `stopped`, `exited (3)` | You stopped hgo, or the program ended. |

The tooltip has the rest: all patched functions and variables, all reasons and the last restarts. There are no pop-ups for saves.

Compile errors are in the Problems view, with the source `hgo`, until they are fixed. The Go extension reports most of them too, so you may see them twice.

## Good to know

- **One program at a time** in each window.
- **It has no terminal.** The program can't read from the keyboard, and terminal colors and cursor movements are left out. Run a terminal program with `hgo run` in the terminal.
- **Stopping.** When the window closes or the extension is turned off, hgo stops the program and exits. A program that hasn't ended after 2 seconds is killed then, because VS Code doesn't wait longer than 5. With **Stop hgo** it has 5 seconds.
- **On Windows** a program can't be asked to end, so stopping kills it. hgo is killed with it and leaves a `hotgraft-*` folder in `%TEMP%`. If VS Code itself crashes there, hgo ends with the next save.
- **Trust.** The extension is off in a workspace that you haven't [trusted](https://code.visualstudio.com/docs/editor/workspace-trust), since it runs the code in it.
- It is plain JavaScript without dependencies. It sends nothing anywhere.

## Install

The extension is packaged with [vsce](https://github.com/microsoft/vscode-vsce), which `npx` fetches from npm (Node.js 22 or newer):

```sh
cd editors/vscode
npx @vscode/vsce package
code --install-extension hotgraft-0.1.0.vsix
```

To try it without installing it, open a window with the extension from this folder:

```sh
code --extensionDevelopmentPath="$PWD/editors/vscode" path/to/your/module
```

Both were tried on Linux, with VS Code 1.151.1; the package also with 1.82.3. On macOS and Windows the extension has not been tried in VS Code itself, nor in a remote window (SSH, containers, WSL).

Publishing it to a marketplace needs the maintainer's account there, under the name that `publisher` in `package.json` has.

## Development

```sh
cd editors/vscode
node --test --test-concurrency=1
```

The tests need Node.js 22 and Go, and nothing from npm. They build `hgo` from the checkout (or use the one in `HGO`) and run a small program with it: start, patch, compile error, restart, stop, and that no process is left. `src/extension.js` is the only file that uses the API of VS Code; `tests/fake-vscode.js` stands in for it, so the tests don't show whether VS Code itself does what the extension expects.

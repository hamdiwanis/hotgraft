# Editors

hgo watches the files on disk, so it works with any editor as it is: run `hgo run` in a terminal and save. An editor that runs hgo itself can also show what happened to each save, and compile errors where they are.

## VS Code

There is an extension in [`editors/vscode`](https://github.com/hamdiwanis/hotgraft/tree/main/editors/vscode) of the repository. It starts and stops `hgo run` for the main package you are in, shows in the status bar whether a save was patched or restarted the program and why, and puts compile errors in the Problems view.

It is not in a marketplace yet. To install it, package it from a checkout. That needs Node.js:

```sh
cd editors/vscode
npx @vscode/vsce package
code --install-extension hotgraft-0.1.0.vsix
```

It needs an hgo that has `-json`, which version 0.5.0 doesn't. Its [README](https://github.com/hamdiwanis/hotgraft/blob/main/editors/vscode/README.md) has the commands, the settings, and where it has been tried.

## Other editors

Run `hgo run -json` and read its [events](cli.md#json). This prints compile errors in the form that most editors can jump to, with [jq](https://jqlang.org):

```sh
hgo run -json ./cmd/server 2>hgo.log |
  jq --unbuffered -r 'select(.event == "compile_error").errors[] | "\(.file):\(.line):\(.column): \(.message)"'
```

For a plugin:

- **Start it** with an argument list, not a shell command line: `hgo run -json [flags] -- PKG [ARGS...]`. The folder it starts in is the program's too. If you got there by a symbolic link, set `PWD` to the name you use for the folder, so that the paths of errors begin with it.
- **Read both outputs, all the time.** Standard output has the events, one per line. Standard error has the messages of hgo and all that the program prints, to show as text. If nobody reads it, the program stops at a full pipe.
- **Ignore what you don't know**, events and fields. If `version` isn't 1, don't interpret the event.
- **Show the state**:

  | Event | |
  |---|---|
  | `building` | Building. After `restarting`, for the restart: the old program still runs. |
  | `watching` | The program runs. |
  | `patched` | The save is live: `functions` and `duration_ms`. Nothing calls those in `startup_only` again until a restart. |
  | `still_running` | A note to the last `patched`: these `functions` are in a call of the old code, maybe for good. |
  | `restarting` | Show the `reasons`, since the program's state is lost. |
  | `compile_error`, `error` | Failed. The program still runs, unless `waiting` follows. |
  | `crashed` | Show the `message`. No program runs until something is saved. |
  | `waiting_for_debugger`, `refused` | A debugger holds the program, or has a breakpoint in the way. |

- **Keep the list of compile errors** from the last `compile_error`. They are fixed with the next `patched`, `unchanged` or `watching`. `column` counts bytes; many editors count characters or UTF-16 units.
- **Stop it** on Linux and macOS with `SIGTERM` to hgo, which stops the program too and kills it after 5 seconds, or on a second signal. If hgo itself is killed, the program still ends, but that can take a few seconds longer, and hgo leaves its temporary folder. On Windows end the hgo process; the system ends the program with it.
- **If the editor crashes**, hgo notices that nobody reads the events, and stops the program (on Windows with the next event).

The first build can fail, and then hgo exits: start it again when something is saved, or let the user do it. If the build for a restart fails, hgo keeps the old program and tries again with the next save itself. After a crash it stays too, and starts the program again with the next save. A command that restarts the program doesn't have to stop hgo: `hgo restart PID` does it, with the process id of hgo or of the program, and works in all of these cases.

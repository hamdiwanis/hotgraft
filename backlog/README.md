# Backlog

What is planned for hotgraft and not started, most useful first. One file for each task. Delete the file, and its line here, in the change that finishes the task.

| Task | |
|---|---|
| [The program goes on running if hgo is killed (Linux, macOS)](killed-hgo.md) | Small, clear fix |
| [Fewer restarts for closures that call generic functions](generic-closures.md) | Removes restarts that happen often |
| [Publish the VS Code extension on the Marketplace](vscode-marketplace.md) | Needs the maintainer's publisher account |
| [A breakpoint set after a patch can crash the program (amd64, without -debug)](breakpoint-crash.md) | Rare, documented; `-debug` avoids it |
| [amd64: the first patch of some functions may wait or restart](stub-room-amd64.md) | Speed and restarts, not safety |
| [Support the final Go 1.28](go-1.28.md) | When it is out, around February 2027 |
| [Changed struct fields without a restart: decide whether it is worth it](struct-fields.md) | Decide first: measured gain is small |
| [Packages that use cgo: patch the Go code without a restart](cgo.md) | A lot of work for few users |

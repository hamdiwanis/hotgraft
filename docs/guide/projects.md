# Real projects

`hgo run` takes a main package, as a directory (`./cmd/server`) or an import path (`example.com/app/cmd/server`), followed by the program's arguments. Unlike `go run`, it doesn't take a list of `.go` files: it needs a package to watch. It works with the usual shapes of Go project.

## Several packages

hgo watches every package of your module that the program imports, not just `main`. Each saved package is compiled on its own and patched under its import path, against the code the program is running now for its other packages.

A save that touches several packages is applied all together or not at all: each changed package is compiled first, dependencies before the packages that import them, and nothing is patched unless all of them compile. Then all of them switch to the new code [in one moment](what-patches-live.md#several-packages). When a package's API changes (a constant, a type, a signature, a generic function), the packages that import it are recompiled and patched too, so changing an exported constant updates every user of it.

A package that a patch imports for the first time is watched from then on, like the ones the program started with.

## Workspaces (`go.work`)

When the package is inside a workspace, hgo patches code in **every module of the workspace**. It doesn't change your `go.work`: it writes a copy with absolute paths and its agent's module added, and points `GOWORK` at the copy for every go command it runs.

```sh
cd ~/src/myworkspace/app
hgo run .            # edits in ../lib patch live too
```

## Vendored dependencies

A program with a `vendor` folder is built from it, as `go build` would. `vendor/modules.txt` has to list what `go.mod` requires, and your files stay as they are, so hgo builds the program in a `go.work` of its own next to a vendor folder that leads to yours. Vendored workspaces work the same way.

## Modules with an older go line

A module whose `go.mod` says `go 1.21` keeps Go 1.21's language rules, such as one loop variable per loop instead of one per iteration (Go 1.22). Adding the agent's module (which needs Go 1.25) to such a module would raise its go line and change those rules, so hgo instead writes a `go.work` that uses both modules and points `GOWORK` at it. Your `go.mod` stays as it is, and patches are compiled with the module's own language version.

## Build flags

```sh
hgo run -tags dev,sqlite -ldflags "-X main.version=dev" ./cmd/server
```

hgo takes the flags of `go build`, on its command line and in `GOFLAGS`. Each has its usual effect in the first build and in every patch, or is refused with the reason. The [table](cli.md#build-flags) has them all. What to know about the common ones:

- `-tags` selects the same files for the build and for patches.
- `-ldflags` are added to hgo's own (`-checklinkname=0`). A value set with `-X` stays set after patches, because patched code uses the program's variable. A variable that no code used before isn't in the program, so the first patch that uses it restarts. `-s` is overridden with `-s=false`, with a warning: patching needs the symbol table.
- `-trimpath` shortens the paths in stack traces of patched functions as well. Compile errors keep the paths on disk.
- `-mod` works as with `go build`: without it, or with `-mod=readonly`, a save that imports a module `go.mod` doesn't require is a compile error, and the program keeps running. With `-mod=mod`, hgo has the go command add it to your `go.mod`, and restarts.
- `-modfile` and `-overlay` are followed too. hgo watches the files that an overlay puts in place.
- `-race` is refused: patches would not be race-instrumented, and mixing instrumented and plain code gives false reports. `-msan`, `-asan` and `-cover` are refused for the same reason, and `-gcflags`, since hgo needs its own; only `-N -l`, for a debugger, turns on [`-debug`](debugging.md#debug). To run without a flag that is in your `GOFLAGS`, override it: `hgo run -race=false .`, or `GOFLAGS= hgo run .`.

## Assembly

A change in a `.s` file restarts the program. Go functions that call assembly are patched as usual: hgo gives the compiler the assembly functions' ABIs (`-symabis`), as `go build` does.

## Embedded files

Packages with `//go:embed` patch normally: hgo gives the compiler the same embed configuration `go build` does.

Saving an embedded file restarts the program right away, and hgo names the file:

```console
hgo ↻ restarting (state is lost)
      embedded file changed: web/index.html
```

Most programs parse their templates or read their configuration once, when they start. With the new contents in the running program, nothing would show them. If yours can take them, [it can say so](#embedded-files-without-a-restart).

- hgo watches the embedded files of every package it watches, in subfolders too. A file that is added to an embedded folder, or matches a pattern such as `templates/*.html`, or is removed, counts as well. The go command decides which files are embedded: without `all:`, names in an embedded folder that begin with `.` or `_` are not.
- A file saved with the same contents changes nothing.
- What changes between the start of the program and the `watching` line is not taken for a save. It is most likely the program that writes there, and it would do so after each restart. If the contents are others now, hgo says `changed while the program started, which does not count as a save`; if it was you, save the file again.
- As long as the code on disk doesn't build, hgo shows the error and the program keeps running. That includes a pattern that no file matches any more.
- Backup, swap and lock files of editors (`index.html~`, `.index.html.swp`, `#index.html#`) and `.DS_Store` never count, also where `go build` would embed them.
- With thousands of embedded files, hgo checks a part of them at each look, so that patches don't wait for them. It can take a second or two to notice a save among 10,000 files.

### Embedded files without a restart

`reload.OnEmbedChange` registers a function that makes again what the program made of its embedded files. hgo then puts new contents into the running program, and calls the function:

```go
import "github.com/hamdiwanis/hotgraft/reload"

//go:embed templates
var files embed.FS

var templates atomic.Pointer[template.Template]

func main() {
	templates.Store(template.Must(template.ParseFS(files, "templates/*.html")))
	reload.OnEmbedChange(func([]string) bool {
		t, err := template.ParseFS(files, "templates/*.html")
		if err != nil {
			log.Print(err)
			return false // restart after all
		}
		templates.Store(t)
		return true
	})
	// ...
}
```

```console
hgo ✓ patched templates/index.html · 48ms
```

- The function gets the files that changed, were added or removed, by the import path of their package and their name there: `example.com/app/web/templates/index.html`.
- It returns whether the program is up to date. If it returns `false`, panics or takes longer than 10 seconds, hgo restarts the program.
- If your program reads its files each time it needs them, as `http.FileServerFS(files)` does, there is nothing to make again: `reload.OnEmbedChange(nil)`.
- It counts for all embedded files of the program. If other code made something of one of them at startup, this function has to see to that too, or return `false` for that file.
- Go code and embedded files saved together are patched together, and the function runs when both are in place. If the code can't be patched, the program restarts, and hgo names both.
- A copy of an `embed.FS`, and what `fs.Sub` or `http.FS` made of one, has the new files too. A copy of an embedded `string` or `[]byte` keeps the old contents, and so does a file that is open.
- Like the rest of the [`reload` package](what-patches-live.md#what-was-made-at-startup), it does nothing in a program that hgo didn't build.

**`-live-embeds`** does the same for a program that says nothing:

```sh
hgo run -live-embeds ./cmd/server
```

That is for programs that serve their files as they are. Scripts, styles and images are live at once, but a template that was parsed at startup stays as it was, without an error. hgo can't tell the two apart. It says so once, below the first such patch. The same goes for a hash of a file that the program computed at startup to put it into a URL: a browser may go on with what it has under that URL.

The program still restarts if

- the `//go:embed` lines changed in the same save,
- the same save adds a global whose initial value is computed, or a package with an `init`: that code runs before the new files are in place,
- the program assigned something else to the variable, or changed an element of an embedded `[]byte`,
- an embedded `string` or `[]byte` gets shorter, and code has a pointer to the variable or was using it all the time,
- the program writes to files that it embeds while it starts: hgo doesn't know then what it has,
- the package uses cgo with `//export`, or SWIG.

Another way is to read the files from disk during development, for example with `os.DirFS("web")` in place of the `embed.FS`, and to parse them on each request.

## cgo

Go code in a package that uses cgo patches live, as long as the C code stays the same. These restart the program:

- A change in the C code: the comment above `import "C"`, or a C file or header of the package.
- A call of a C function that the program was built without, because nothing called it. `n, err := C.f()` needs other code than `n := C.f()`, so the first call of that kind restarts too.
- Any change in a package with `//export` functions, or one that uses SWIG.

Keep `//export` functions in a small package of their own.

On macOS the agent itself uses cgo, so the program needs a C compiler (the Xcode command line tools) even if your code has no cgo. `hgo` itself needs none.

## Environment

hgo runs the program with your environment. The program's stdin, stdout and stderr are connected to your terminal; hgo's own messages go to stderr. Ctrl-C stops the program and hgo, and the program receives it once, as under `go run`. A `SIGTERM` sent to hgo is passed on, and closing the terminal (`SIGHUP`) ends the program and hgo. If the program doesn't exit within 5 seconds, or on a second Ctrl-C, hgo kills it. hgo exits with the program's exit code, except that at a terminal it [stays after a crash](cli.md#stopping-and-exit-codes) and waits for the fix.

## Containers

Run hgo inside the container, next to the program, with the source mounted from your machine:

```sh
docker run --rm -it -v "$PWD":/src -w /src -p 8080:8080 -e GOFLAGS=-buildvcs=false golang:1.27 \
  sh -c 'go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest && hgo run ./cmd/server'
```

`-buildvcs=false` is for a module in a git repository: git refuses to read one that belongs to another user, as yours does to the container's root on Linux, and the go command then fails with `error obtaining VCS status`. The program has to listen on all addresses (`:8080`), since `127.0.0.1` in a container can't be reached from outside.

hgo and the program talk over a Unix socket and exchange file names, so they have to share a file system and process ids. hgo can't patch a program in a container from outside it, or one on another machine.

## Larger packages

A patch recompiles the whole changed package, so its time grows with the package's size:

| Program | Patched package | Patch time |
|---|---|---|
| `examples/server` | a few hundred lines | 40–60 ms |
| go-httpbin | its main handler package | ~100 ms |
| glance | ~10,000 lines | ~265 ms |

The compile is most of it. Splitting a very large package is the main lever.

hgo notices saves by looking at the files' sizes and times, which needs no support from the file system, so edits made outside a container are seen through a bind mount too. In a large program a look takes longer, so hgo looks less often, to stay below 5% of one core: with 3,000 source files in 300 packages, about eight times a second.

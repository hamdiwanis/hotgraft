# Tests on save

```sh
hgo test ./store
```

`hgo test` runs the tests of a package, like `go test`, and again after each save. The test program stays alive between the runs: hgo patches it with what you saved, and the tests run again in the same process. What `TestMain` set up, such as a database container or a loaded fixture, is still there.

```console
$ hgo test ./store
hgo › building the tests of ./store
hgo ● watching the tests of ./store · 1 package · pid 5120
ok  	example.com/app/store	2.318s
                                                    # edit a function, save
hgo ✓ patched store.Total · 58ms
--- FAIL: TestTotal (0.00s)
    store_test.go:12: Total() = 41, want 42
FAIL
FAIL	example.com/app/store	0.061s
FAIL
```

You can edit the tests too: change one, add one, remove one, or add a `_test.go` file. The output, on standard output, is that of `go test`, also with `-v` and `-json`. hgo's own messages go to standard error. The [command reference](cli.md#hgo-test) has the flags.

## When it pays off

A run after a save costs

- with `go test`: compiling the package with its tests, linking the test program, `go vet`, starting the program, and the setup in `TestMain`;
- with `hgo test`: compiling the package with its tests, and loading the code. Then the tests run, as in both.

So you save the link and the setup. But the compile is not cheaper: hgo compiles a changed package twice, at the same time, to learn [what its closures capture](../internals/how-it-works.md#_3-find-what-changed). In a large package that costs about as much as the link saves.

From a save to the result, for a change in one function (median of 5 to 7 saves, Go 1.27):

| Package | `go test` | `hgo test` | CPU time |
|---|---|---|---|
| A few functions, with a setup of 3 s | 4.4 s | 0.4 s | 0.38 s and 0.12 s |
| A few functions, no setup | 1.6 s | 0.5 s | 0.37 s and 0.12 s |
| glance: 10,000 lines, over 300 dependencies | 11.3 s | 9.8 s | 3.7 s and 3.8 s |
| go-httpbin: 150 KB of tests, one test run | 6.3 s | 7.1 s | 2.0 s and 2.2 s |

The machine had 4 cores and about ten times more to do than it could, so the times are several times longer than on yours. Compare them with each other, not with your own.

- **An expensive `TestMain` is the reason to use it.** A container that takes 5 seconds to start costs that once, not with each save.
- **A small package** gets its results sooner too.
- **A large package without a setup gains nothing.** Use `go test`, or `hgo test -fresh`, which runs it on each save.

## When a result can differ from `go test`

`go test` starts a new process for each run. `hgo test` does not, and that is the point of it, but a test can notice. It is like the second round of `go test -count=2`: **what a run leaves behind, the next one finds.**

| What | What hgo does |
|---|---|
| A test changes a package-level variable: a counter, a cache, a registry. | The next run starts with it as it was left. hgo compares the variables of your packages before the first run and after each, and names those that changed, once. It doesn't see changes behind a pointer or in a map that was there before. |
| A test leaves files, rows in a database, environment variables or goroutines behind. | The next run finds them. hgo can't tell. |
| You change a function that only runs before the tests: `TestMain`, `init`, what they call, or what `sync.Once` runs. | **It restarts**: `runs only once: store.seed, for store.TestMain`. |
| You change the initial value of a variable. | The next run has the new one, also in a table of test cases. If something that runs only once may have used the variable, or a test changed it, hgo restarts. A [computed](what-patches-live.md#computed-values) one also restarts if code in a test could change it, whether that test ran or not. |
| You add a variable whose initial value is computed (`var re = regexp.MustCompile(...)`). | It gets the value before the next run, while `go test` does that before `TestMain`. If it uses a variable that your code or tests change, or `testing.Short`, or the environment while they set some of it, [hgo restarts](what-patches-live.md#new-globals-with-a-computed-value). |
| You change the fields of a struct. | It [patches](what-patches-live.md#struct-fields) if no value of the old type is left from an earlier run or `TestMain`, and restarts otherwise. |
| `TestMain` may have called a function that you change, but as a function value or through an interface. | It is patched, and hgo says that what the function did then stays. |
| A goroutine that `TestMain` started, such as a server, is in a loop that you change. | The loop runs its old code until the function is called again, as in [`hgo run`](what-patches-live.md#when-does-new-code-run). |
| You change what `TestMain` does after `m.Run`. | That runs once, with the newest code, when hgo exits or restarts. |

```console
hgo · this run starts with what earlier ones left in store.count; hgo test -fresh has a new process for each run
hgo · store.addUser may have run before the tests, and what it did then stays; hgo test -fresh has a new process for each run
```

Everything else that hgo [can't patch](what-patches-live.md) restarts the test program, which then runs anew, with its setup.

If a result surprises you, or your tests aren't made to run twice, there is a simple way out:

```sh
hgo test -fresh ./...
```

**With `-fresh`, hgo runs `go test` itself after each save**, so the result is that of `go test`, because it is one. Nothing is patched and nothing is kept. It takes all flags of `go test`, also those that `hgo test` refuses, such as `-race`, `-cover` and `-bench`, and any number of packages.

Before you push, run `go test`: `hgo test` also leaves out `go vet`, and builds without inlining.

::: tip
Tests that pass with `go test -count=2` can run twice in one process, so they are usually fine under `hgo test`. To make state new for each run, set it in the test (or in a helper it calls) rather than in a variable's initial value. To make something again when code was patched, register it with [`reload.OnPatch`](what-patches-live.md#what-was-made-at-startup): the tests start when these functions are done.
:::

## What starts a run

A save that changes code of the package, its tests or any other package of your module or workspace that they use. A comment doesn't, and neither do files that the tests read, such as those in `testdata`. Files embedded with `//go:embed` restart the test program, unless it runs with [`-live-embeds` or has a function for them](projects.md#embedded-files-without-a-restart).

A save during a run is patched when the run is over. If the run still goes on 5 seconds after the save, because of an endless loop for example, hgo ends it and starts anew.

## Limits

- One package at a time, except with `-fresh`.
- A `TestMain` that calls `m.Run` more than once is not supported.
- A function that isn't in a `_test.go` file and didn't change keeps its [old line numbers](what-patches-live.md#line-numbers) in stack traces.
- Benchmarks, profiles, fuzzing, coverage and the race detector need `-fresh` or `go test`: hgo builds without inlining, and patches are not instrumented.

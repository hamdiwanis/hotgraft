# What patches live

hotgraft replaces **function bodies**. Anything that keeps the shape of your data the same can be patched into the running program. Anything that changes the shape of data already in memory needs a restart, and `hgo run` does that for you.

## At a glance

| Change | Result |
|---|---|
| Function and method bodies | <span class="chip live">live</span> |
| Closures, including ones created at startup (middleware, handlers registered in `init`), if [what they capture](#closures) stays the same | <span class="chip live">live</span> |
| Generic functions and methods of generic types, in every package that uses them | <span class="chip live">live</span> |
| Range-over-func loop bodies | <span class="chip live">live</span> |
| Constants, including ones used by other packages (the packages that import it are recompiled and patched too), and new names at the end of an `iota` block | <span class="chip live">live</span> |
| New functions, including one called from another package in the same save | <span class="chip live">live</span> |
| Editing a function an earlier patch added | <span class="chip live">live</span> |
| Using a type in a new way: printing it, passing it as an interface, calling a method that nothing called before | <span class="chip live">live</span> |
| New methods, unless [something looks for them](#methods-and-interfaces) | <span class="chip live">live</span> |
| A function's or method's signature, with every caller updated in the same save, unless [something else could call the old one](#signatures) | <span class="chip live">live</span> |
| New or changed struct fields and tags, also swapped ones or one that goes from `*A` to `*B`, if [no value of the old type is in use](#struct-fields) | <span class="chip live">live</span> |
| New calls into std or module packages the program never used | <span class="chip live">live</span> |
| New imports, including packages with `init` code (it runs once, as at startup) and `import _ "x"` for a driver or plugin | <span class="chip live">live</span> |
| New global variables with a constant or zero value | <span class="chip live">live</span> |
| New globals whose value is computed (`var cache = newCache()`, a map literal), if [what they use is as it was at startup](#new-globals-with-a-computed-value) | <span class="chip live">live</span> |
| A global's initial value (`var limit = 10` to `20`, a row in a table of structs), if the program [has not changed the variable and nothing at startup used it](#new-initial-values) | <span class="chip live">live</span> |
| A global's computed initial value (a regular expression, a template, a row in a map), if it [only is a value, and only the variable has it](#computed-values), and the values of others that are computed from it | <span class="chip live">live</span> |
| Removing a global whose computed value left nothing behind, or moving it to another line or file | <span class="chip live">live</span> |
| Anonymous struct types, `defer`/`recover`, new goroutines | <span class="chip live">live</span> |
| Functions that call assembly functions | <span class="chip live">live</span> |
| Go code in a package that [uses cgo](projects.md#cgo) | <span class="chip live">live</span> |
| Functions deleted and put back, changed or not | <span class="chip live">live</span> |
| Code in any package of your module or workspace, including paths with a dot (`example.com/lib.v1`) | <span class="chip live">live</span> |
| The signature of a function that is generic, is used as a value, or is called by startup code or a running loop, and of a method that belongs to an interface | <span class="chip restart">restart</span> |
| A function that now keeps a pointer it only looked at before, if [a loop that is running passes it a variable on its stack](#pointers-to-the-stack) | <span class="chip restart">restart</span> |
| New or changed struct fields, if [a value of the old type is in use](#struct-fields) or could be: a cache, a global, a running loop that has one | <span class="chip restart">restart</span> |
| A method that makes the type implement an interface (`String`, `MarshalJSON`, `Unwrap`, `Flush`), or whose removal ends that | <span class="chip restart">restart</span> |
| A new name in the middle of an `iota` block, or another edit after which [a value belongs to another name](#renumbered-constants) | <span class="chip restart">restart</span> |
| Adding or removing a type inside a function, if other functions further down (or in later files) [declare types too](#types-inside-functions) | <span class="chip restart">restart</span> |
| New globals whose value is computed in [other cases](#new-globals-with-a-computed-value), and removing one that did more than compute a value | <span class="chip restart">restart</span> |
| Changing a global's type, even to one of the same size | <span class="chip restart">restart</span> |
| A global's initial value in [other cases](#new-initial-values), and a computed one that [something else may have](#computed-values) | <span class="chip restart">restart</span> |
| A function that becomes a variable, or the other way round | <span class="chip restart">restart</span> |
| A generic function that uses its type parameters in a new way (a `map[string]T` it did not have before) | <span class="chip restart">restart</span> |
| `init` functions, `var _ = register(...)` and other package initialization code | <span class="chip restart">restart</span> |
| Removing `import _ "x"`: what the `init` of `x` registered can't be taken back | <span class="chip restart">restart</span> |
| Files embedded with `//go:embed`: [changed, added or removed](projects.md#embedded-files). With [`reload.OnEmbedChange` or `-live-embeds`](projects.md#embedded-files-without-a-restart) they are <span class="chip live">live</span> | <span class="chip restart">restart</span> |
| Assembly (`.s` files) | <span class="chip restart">restart</span> |
| C code, the first call of a C function, and any change in a package with `//export` or SWIG ([cgo](projects.md#cgo)) | <span class="chip restart">restart</span> |
| `go.mod` or `go.work`, or a dependency of a `replace` directive, once a save needs them | <span class="chip restart">restart</span> |
| Compile errors | <span class="chip error">shown</span> the program keeps running the last good code |

A restart is what a restart-on-save tool would have done anyway, so `hgo run` is never worse than one.

## When does new code run?

A patch changes where a function's **next call** goes:

- A request handler runs the new code on the next request.
- A background goroutine that calls a function on each tick runs the new code on the next tick.
- A function that is **already running** finishes on the old code. Goroutines in the middle of it are never disturbed.

That last point matters for long loops:

```go
// The loop body is in main's frame: main never returns, so edits
// to this body never take effect until a restart.
for {
	frame := render(state)   // ...but edits to render() do
	draw(frame)
}
```

Put the work of a long-running loop in a function, and edit that function.

If you do edit such a function, hgo looks 2 seconds after the patch whether it runs on with its old code, and tells you:

```console
hgo ✓ patched main.loop · 31ms
hgo ! main.loop still runs its old code; the new one is used the next time it is called
```

That is no error. A slow request handler can be named too, and its next request gets the new code. For a loop that never ends there is no next call: [`hgo restart`](cli.md#hgo-restart) starts the program with the new code. hgo says nothing if another call already runs the new code, if you save again within the 2 seconds, or if a debugger is attached. A function that is [only called at startup](#what-was-made-at-startup) it names with the patch.

## New imports

A package that a save imports for the first time is loaded, and its `init` runs at that moment, while the program is running. What it registers is there from then on: the next `sql.Open` or `image.Decode` finds the driver or format. Code that has run already doesn't run again, so a list of plugins that `main` made at startup stays as it was.

The `init` runs just before the save's other changes take effect. If it calls code of your program that the same save changes, or uses a variable whose [initial value](#new-initial-values) it changes, it could keep what the old one says, so hgo restarts: `a new package starts with code that this save changes: config.Get`. hgo finds such calls through functions and methods, but not those through an interface or a function value.

The `init` of a package doesn't run backwards. Removing `import _ "x"` restarts the program. Removing a named import doesn't, although a package can register something as well: run [`hgo restart`](cli.md#hgo-restart) if that matters.

## Globals and state

Patched code uses the program's own globals, so state is shared: a counter patched code increments is the same counter the rest of the program reads.

A new global with a constant or zero value (`var hits int`, `var greeting = "hi"`) is created with the patch and keeps its value across later patches.

A global that is there but was never used restarts on its first use if it points to something computed at startup (`var conf = &Config{Port: port()}`): it was left out of the program.

`init` functions and other package initialization code already ran, and a patch can't run them again, so changing them restarts. Constants are different: their values are compiled into the code that uses them, so changing one patches every function that uses it, in any package. It restarts if [a value belongs to another name](#renumbered-constants) then, since the program may have stored it.

### New initial values

```go
var limits = []Limit{
	{Path: "/search", PerMinute: 30},
	{Path: "/upload", PerMinute: 5},   // edit, add or remove rows
}
```

When you change the initial value of a global that the program has, the program gets the new one, as if it had started with it:

```console
hgo ✓ patched main.limits · 38ms
```

That works for values the compiler can lay out before the program runs: numbers, strings, structs, arrays and slices of such values, pointers to them, and functions in them. It restarts instead if

- **the program changed the variable**, or anything the value contains, such as one element of a slice. The new value would undo that.
- **startup used it.** What an `init` function or the initial value of another global made of the old value would stay as it was. hgo looks at all the code that startup may call, in every package that can use the variable, and restarts if any of it does so.
- **the value is computed**, by a function call for example, unless it meets the conditions [below](#computed-values). Maps are computed too: the program fills them when it starts.
- **the variable changes its type.**
- **it gets shorter while in use.** A loop over a slice by index would run past the new end. If a slice or a string in the value gets shorter, a pointer `nil`, or an interface holds another type, no function that uses the variable may be running, and no code may have a pointer to it (`&limits`, or a variable that is a pointer itself). Neither may code use it that can run although it is gone from the source: a function you deleted, or a closure that [keeps its old code](#closures).
- **code has a pointer to an element of a slice** in the value (`&limits[i]`), and that slice changes. It gets a new array, and the pointer would stay with the old one.

Code that has a pointer to the variable, or to an object in it, sees the new values too: with `var store = &Store{Limit: 10}`, the server that `main` made with `NewServer(store)` gets the new limit. A slice whose elements change gets a new array, so code that copied a slice, a string or a number out of the variable keeps what it copied: a router built in `main` from a table of routes still has the old routes. That is the same as with a function that `main` called once, and [`reload.OnPatch`](#what-was-made-at-startup) helps with both. A function in the middle of its work can see the old value first and then the new one, as if another goroutine had assigned it.

A variable that gets its value from `-ldflags "-X main.version=..."` keeps that, whatever the source says, as in a fresh build.

### Computed values

```go
var versionRE = regexp.MustCompile(`^v\d+$`)   // edit the expression

var engines = map[string]string{              // or a row
	"kagi": "https://kagi.com/search?q={QUERY}",
}
```

If the initial value of a global has to be computed and is another one after a save, hgo runs its code again, with the new code of the functions that it calls, and sets the variable together with the rest of the patch. The globals whose initial values are computed from it are computed again too. hgo can't compare such a value with the one that the program started with, so it has to see that the old one can go without a trace: in the source of your packages, in the compiled code, and in the memory of the program. All of this has to be so:

- **Nothing may have changed it.** No code assigns to the variable or to something in it, takes the address of it, slices an array in it (`key[:]`), or calls a method that could change it or a part of it: `rules[0].enable()` with a pointer receiver, or `roles["admin"].add("write")` on a map type. hgo goes by names: `x.rules = nil` anywhere counts for each field `rules` that a pointer in the value leads to.
- **Nothing else has it.** If code copies the variable, or a pointer, map, slice or function in it, to another variable, to a field or as an argument (`newServer(engines)`), that copy would stay the old one. The same goes for a goroutine that was started with it (`go poller.run()`), and for an iterator (`maps.Keys(engines)`). A function out of a table can be called right away or from a local variable (`if f, ok := commands[name]; ok { f() }`), but not stored, passed on or used in a closure. Calls of its methods, lookups, and functions such as `len`, `slices.Contains` or `fmt.Println` are fine. So are copies of a number or a string, which keep what they copied, as [above](#new-initial-values).
- **Nothing in the program's memory has it either.** The source doesn't tell everything: a loop over `routes` can hand each row to a handler, and `plans["free"]` can end up in a user. So right before the new value takes effect, hgo looks through the program's variables, the stacks of its goroutines and the heap for anything that has a pointer into the old one. The program stands still meanwhile, for a few milliseconds, or about 50 ms if it keeps a million values. If something has one, the program restarts, and hgo says what: `a goroutine in main.(*Poller).loop still has something of the old one: main.poller`. It can't find a row that only has strings, numbers and pointers to other globals, because nothing in such a copy leads back to the table. If `main` registers a closure for each row of a table of names and paths, or starts a goroutine for each, these keep the old texts after the patch, as with any string that was copied. [`reload.OnPatch`](#what-was-made-at-startup) can make them again.
- **Startup did not use it**, apart from the initial values that are computed again. Your packages' `init` functions count, and so does what they may call.
- **The old code only computed a value.** It may call functions of yours, and those of the standard library that only make something of their arguments: `regexp.MustCompile`, `template.New(...).Parse`, `strings.NewReplacer`, `errors.New`, `fmt.Sprintf`, `time.Date`, `slices.Concat` and the like. What opens a file, starts a goroutine, takes a lock, registers something or calls a library that hgo does not know may have left something behind, or would do it twice.
- **It has no state that hgo can't see**: an interface other than `error`, a channel, a `sync.Mutex` or another struct of a library, an error of a type of its own, or a function that counts in a variable of its own or in what its method belongs to (`counter.next` as a value).

This is about a change of the initial value itself. If you only change a function that it calls, such as `defaultPort` in `var addr = ":" + defaultPort()`, the function is patched and the variable keeps what it got at startup, until the next restart.

For the new value the conditions of [new globals](#new-globals-with-a-computed-value) hold as well. It also has to come out as it would at startup: `filepath.Abs` restarts the program if its code calls `os.Chdir`, and `time.Unix` or `time.Parse` if it sets `time.Local`. An error variable stays the same error and only gets another text, so `errors.Is` still finds one that was returned before. That takes a call of `errors.New` or `fmt.Errorf` right in the declaration, before the save and after it: `var errFull = errors.New("full")`. Any other changed error restarts the program, such as `var errDone = io.EOF`, which is the error of another variable.

A global that is gone from the source does not restart the program if its code only computed a value in this sense. The same goes for one that moved to another line or file, and for another order of values that don't depend on each other. A save that also changes the fields of a struct type restarts.

### New globals with a computed value

```go
var versionRE = regexp.MustCompile(`^v\d+$`)

var cache = newCache(1000)
```

When a save adds such a global, hgo runs the code of its initial value as part of the patch, once, before any of the new code can use the variable. Several are set in the order in which a start of the program would do it. The globals that the program has are not touched, and later patches leave the new ones alone as well.

```console
hgo ✓ patched main.handler, main.versionRE · 62ms
```

**The code runs while the program does**, not before `main`. So it does what it does now: it opens the connection, starts the goroutine or registers the metric at that moment, and it sees files and the settings of libraries as they are by then. If `main` has configured a library that the initial value asks (`viper.GetString("name")`), a restart would give the variable another value. Restart by hand if that matters.

The program restarts instead if

- **it uses a global that the program changes**, of any package of yours. After a start it would find the first value, and since such code normally runs before anything else, it may not take the lock that others take. hgo looks for assignments, `&x`, method calls and the like in the source, and for tables that are only passed around, it checks that they still hold what the source says.
- **it uses something from the same save that is not live yet**: an existing function that changed, if it is called by one that didn't or used as a value, or a global with a new initial value.
- **other initialization code changed too**: `var _ = register(...)`, an `init` function, or the initial value of another global that [can't be computed again](#computed-values). Removing a global counts as well if its code may have left something behind, since that can't be undone.
- **it reads an environment variable, and your code sets some** (`os.Setenv`). hgo can't tell if a library does, such as one that loads a `.env` file.
- **it defines a command line flag**, since flags are parsed at startup.
- **it declares a type**, inside a function literal: such types are numbered through the package.
- **it fails**: it panics, or takes longer than 10 seconds. hgo prints the panic, and nothing of the save is live before the restart.

If you want to keep patching in such a case, compute the value when it is first used, with `sync.OnceValue` or in a function.

## What was made at startup

A program that builds its router, parses templates or fills a cache once, at startup, still has what the old code made after a patch. hgo says so if you edit such a function:

```console
hgo ✓ patched main.newRouter · 38ms
      main.newRouter is only called at startup: reload.OnPatch or hgo restart runs the new code
```

The program can make it again: `reload.OnPatch` registers a function to be called after each save that hgo patched, with all of its new code in place.

```go
import "github.com/hamdiwanis/hotgraft/reload"

var routes atomic.Pointer[http.ServeMux]

func main() {
	routes.Store(newRouter())
	reload.OnPatch(func(reload.Patch) { routes.Store(newRouter()) })
	// ...
}
```

`go get github.com/hamdiwanis/hotgraft` adds the module. You can leave the call in: in a normal build nothing calls the function, and the package brings in nothing of hgo's agent. Under `hgo run`, hgo uses the package it carries, whatever version `go.mod` names, also with a `vendor` folder or a workspace.

- The functions are called one after another, in a goroutine that is none of the program's, so share what they make through a lock or an atomic value. Saves that are patched while they run are reported together in one more call.
- `Patch.Funcs` has the patched functions by full name (`main.newRouter`), and `Patch.Vars` the variables that got an initial value (`main.limits`).
- They can be edited like other code, and are called for that save with their new body. If one panics, the panic is printed and the program carries on.
- `OnPatch` returns a function that removes the registration, for one that belongs to a request or a connection.
- They are not called at startup or after a restart, when the program makes everything anyway.
- Adding a call of `OnPatch` to `main` or `init` registers nothing until the program restarts, as with any code there.
- What was made of files embedded with `//go:embed` has a function of its own, [`reload.OnEmbedChange`](projects.md#embedded-files-without-a-restart).

If only a [closure](#closures) in such a function changed, a handler that it registered for example, hgo says nothing: the handler is live.

hgo names only functions that surely don't run again: those that `main`, an `init` function or the initial value of a variable called directly, or others like them, and that nothing else in your code can call. If a function is also used as a value, called in a goroutine or through an interface, or in a loop that `main` is still in, or if `main` may not have come to the call yet, hgo says nothing, even where you know that the call won't come again. That goes for a program too whose `main` runs through a function value, as with many command-line libraries, and after an edit of `main` itself until the next restart.

To run something outside the program, such as a browser refresh, use [`-on-patch`](cli.md#on-patch).

## Closures

A closure created before a patch (middleware built once at startup, say) runs its new code too, as long as it captures the same variables. That includes closures created in `init`, such as handlers registered there: editing the handler's body patches live, while editing the rest of `init` restarts.

A closure holds the variables it captured, in the order the compiler gave them. When an edit makes it capture other variables, the ones that already exist can't run the new code: they don't have what it needs. The enclosing function is patched, so closures it creates from now on are new, and those it created before keep their old code. hgo says so:

```console
hgo ✓ patched main.routes · 34ms
      closures already created by main.routes keep their old code: what they capture changed
```

Restart (Ctrl-C and run again) if you need those to change as well.

The compiler names closures by their position in the function. hgo matches them by what they are, so adding or removing one doesn't mix up the others. Where it can't tell which is which, for example when one of several is removed and the rest are edited in the same save, those that already exist keep their old code.

## Methods and interfaces

Code that calls a new method directly finds it. Code that asks a value for its methods while the program runs doesn't: a type assertion like `v.(fmt.Stringer)`, and with it `fmt`, `encoding/json`, `errors` and `net/http`, looks in a table that the program was built with. So hgo compares the methods in that table with those of the new code and restarts if the difference could be noticed:

- The type now implements an interface that any package of the program knows, or no longer does. hgo names it: `method set changed: *store.Item now implements fmt.Stringer`. It can be one that a later save adds.
- An exported method is new or gone, and the program has code that looks methods up by name or goes through all of them: `net/rpc`, GORM, testify's suites or another use of `reflect`. In such a program a new helper method stays live if it is unexported. Templates are no problem, see below.
- With Go 1.28, a type gets a method of its own in place of one from an embedded field, or loses it, and either of the two above can find it: `promoted method changed: store.(*Item).Close, which is a method of io.Closer`. Before Go 1.28 that patches live.

A method that none of this applies to is live, and so is any method of a type whose values never get into an interface. It makes no difference whether the receiver is a pointer.

### Methods for templates

A new method can be used in a template right away. `text/template` and `html/template` look for a method each time a template runs, and hgo answers that from the newest code:

```go
func (c *Cart) Total() int { ... }   // new: {{.Total}} works, without a restart
```

The same goes for a method that is removed, which a template no longer finds, and for one that gets another signature or comes from an embedded field. The type can be declared anywhere but inside a function. If the save also brings code that has to be [initialized](#new-globals-with-a-computed-value), and that has to do with the type, the program restarts: that code runs before the new method can be found.

This is only for these two packages. Others may look at a type once and remember what they found: GORM asks a model for its hooks (`BeforeSave`) at the first use and would never call one that came later. hgo can't tell that from the outside, so in a program with such code an exported method that is new or gone restarts, for templates too. The reason names the package: `method set changed: *store.Item has a new method Total, and gorm.io/gorm/schema looks up methods by name`.

## Signatures

Adding a parameter or a result patches live if the same save updates all callers. Calls that are under way finish in the old code, and all later ones go to the new.

```go
func price(n int) int { ... }               // before
func price(n int, tax rate) (int, error)    // after: live, with its callers
```

Code compiled against one signature can't call a body built for another. So this is only right if nothing can call the old function any more, and hgo restarts if it can't be sure of that. The reason says what is in the way:

- The function is used as a value: `http.HandleFunc("/", handle)`, `hooks["x"] = f`, a method value like `s.handle`. The value still points to the old function. It is enough that an earlier version of the code did this since the program started.
- A function that calls it doesn't return: `main`, or a goroutine with a loop. hgo waits half a second for the callers to return. A loop that calls it through another function is no problem.
- `init` or the initial value of a global calls it. That only runs at startup.
- It is a method that belongs to an interface which any package of the program knows (`Close() error` and `io.Closer`), or an exported one in a program that looks methods up by name, unless [only templates do](#methods-for-templates).
- It is a method whose receiver was a pointer and no longer is, or the reverse.
- It is a generic function, or a method of a generic type.
- It made closures that exist, and the new ones [capture something else](#closures).

If a caller isn't updated, it is a compile error, and the program keeps running. [How hgo makes sure](../internals/signatures.md) has the details. `hgo patch` never patches a changed signature.

## Several packages

When a package's API changes (constants, types, the types of variables, signatures, the bodies of generic functions), hgo recompiles the program's packages that import it and patches them too. A save that touches several packages is applied all together or not at all: every changed package compiles first. If one doesn't compile, nothing is patched, and the packages of that save are tried again with the next one.

The program gets the new code of all packages in one step. All of it is loaded first, while the program runs on, and then every changed function is switched and every variable set in the same moment, with all goroutines stopped. Once any new function has run, no call reaches an old one any more. If something goes wrong before that, the program goes on with the old code as if nothing had happened.

What you save while hgo is still compiling becomes part of the same patch. You see neither a mix of the two saves nor an error message about code that you have put right already.

What is under way at that moment finishes as described [above](#when-does-new-code-run): a request handler that is running stays on its old code, and what it calls from then on is new. So a request that the switch falls into can still see both, as with a patch of a single package. Requests that begin later can't.

## Pointers to the stack

Go keeps a variable on the stack of its function also if you pass on its address, as long as the compiler sees that nobody keeps that address:

```go
func handle(j *Job) int { return j.N } // an edit adds: queue = append(queue, j)

func loop() {
	for {
		var j Job // on the stack of loop, since handle doesn't keep it
		handle(&j)
	}
}
```

If an edit makes `handle` keep `j`, the new `loop` puts the variable on the heap, and hgo patches both, also if they are in different packages. But the old `loop` may be in the middle of its loop, and what it passes on would be overwritten as soon as it goes on. So the patch takes effect at a moment when no goroutine is in an old version of a function like `loop`. A request handler gets out of the way by itself. If one is still running after half a second, hgo restarts the program, and says which function keeps what: `main.handle now keeps j, which can be on the stack of main.loop, which is still running`.

It also restarts if `main` is such a function, or one that was deleted, or a closure that [kept its old code](#closures). The same goes for a function that now returns what it gets, or passes it on to one that keeps it, for strings and slices made for a call, and for variables that closures share with the function around them. Keeping a copy (`c := *j; queue = append(queue, &c)`) always patches live, and so does an edit after which a function keeps less than before.

All of this holds for generic functions and methods of generic types too. Only for a function that one of them is passed, such as `f` in `func Map[T, U any](xs []T, f func(T) U) []U`, hgo can't always tell what an edit does with its results. If they may be pointers and that stays open, it restarts: `main.Map[...] may now keep a variable on the stack of main.loop, which is still running`.

## Renumbered constants

```go
type Status int

const (
	New Status = iota
	Packed            // new: Shipped was 1 and is 2 now
	Shipped
	Done
)
```

What the program has stored as `Shipped` is the number 1. The new code would take it for `Packed`. So hgo restarts, and says which name lost its value to which: `constants renumbered: main.Shipped was 1, which is main.Packed now`.

It compares the constants of a `const` block that uses `iota`, and those of a type that the package defines, such as `type Status int` or `type Kind string`, wherever they are declared, also inside a function. It restarts if a value that one name had since the program started now belongs to another name, and one of the two is a name that got another value. So these edits restart: a new name in front of others, also of flags (`1 << iota`), one that is removed from the middle, and two that swap. These patch live:

- a new name at the end, and removing the last one;
- another name for the same value, and `_` in place of a name;
- a new value that no other name had, such as `const limit = 5` to `10`, or another text for a `Kind`. What the program has stored stays as it was, and may be a value without a name then;
- a constant that stands for another one, such as `const Default = Low` to `High`.

A name that only counts, such as `numStatus` at the end of the block, is a name like the others: a new one in front of it restarts the program. A program can store it too, for "none" for example, and a new name in front of the last real one looks just the same to hgo. To add names live, count outside the block: `const numStatus = int(Done) + 1`. What the program made with the old count, such as a slice with an element for each name, keeps its size then.

Values that depend on constants of other packages count as well. If hgo can't read the compiled package they come from, for example because it was compiled by a newer version of Go than hgo itself, it doesn't compare such a constant.

## Struct fields

hgo patches a change to the fields of a struct **if the program has no value of the old type in use**. A value that the program holds is laid out in the old way, and Go code has the place of every field built in, so the program restarts if there is one.

That covers what is typical of a server between two requests: the types of requests, replies and database rows, which are made, used and dropped. Fields can be added, removed, renamed, reordered, or get another type or tag, together with the code that uses them. `encoding/json`, `encoding/xml`, `encoding/binary` and `encoding/gob` see the new fields and tags, and so do `yaml.v2` and `yaml.v3`, `validator` (also in `gin`), `sqlx`, `gorm`, `pgx`, `gorilla/schema`, `goccy/go-json` and `json-iterator`. Generic code can use the type: `slices`, `maps`, iterators, or your own functions and types, such as `Page[User]`. The fields of `Page` itself can change too.

A type whose values the program keeps still restarts it: a cache, the server with all its settings, a value in a global. hgo names the reason:

```console
hgo ↻ restarting (state is lost)
      type changed: store.User, and 12 values are in use, one is a value of it
```

It also restarts, to be on the safe side, if

- a goroutine is in a function that uses the type, and stays there. For `main` that is always so;
- a [closure](#closures) goes on with its old code, since this save or an earlier one, and is still in use. If it captures nothing, hgo can't tell and restarts;
- a package-level variable had a value of the type from the start, or the value is a constant one that is in an interface. A variable or such a constant that an earlier save removed counts too;
- something may have noted what the fields are, such as a cache with `reflect.Type` keys. That goes for tags too. hgo empties those of the packages above. Others restart the program, unless it [empties them itself](#emptying-a-cache);
- the values are too small to find: less than 16 bytes without a pointer, or nothing but one string or slice if the type has methods. The same goes for slices of a type without pointers;
- the save also brings code that has to be [initialized](#new-globals-with-a-computed-value), and that uses the type, or a function or variable of the packages with the change. A new error (`errors.New`) or regular expression doesn't, but a computed value that [changed](#computed-values) does;
- the changed type is generic, and the new code no longer has an instance that the program had, such as `Page[int]`;
- the type is declared inside a function, or a package that uses it has assembly or C code, or turns an `unsafe.Pointer` into one: that value can be outside the Go heap, in memory from `mmap` for example;
- the `init` of a package may have made a value before hotgraft was there.

When requests come in all the time, one is always being answered and has a value. hgo tries again for about two seconds and then restarts.

### What it costs

To find the values, the agent notes the type of each one when it is made. The program under hgo needs more memory for that, up to twice as much, and a little more time. On Linux, amd64, with Go 1.27:

| Program | Time on the CPU | Most memory |
|---|---|---|
| A server answers requests with JSON | + 5% | 17 → 22 MB |
| Nothing but small values, made and dropped | + 16% | 31 → 50 MB |
| A million values that the program keeps | the same | 140 → 260 MB |

The search stops the program for a moment, only when the fields of a type changed: about 0.6 s with 16 million values (770 MB) on the heap, and the garbage collector ran for 2 s before that. With a small heap it is not noticeable.

If that is too much for your program, turn it off. Changed struct fields restart the program then:

```sh
hgo run -struct-fields=false ./cmd/server
```

### Emptying a cache

`reload.BeforeTypeChange` registers a function to be called right before the fields or tags of a type change. It can drop what would restart the program: values that can be made again, and what was noted about a type.

```go
import "github.com/hamdiwanis/hotgraft/reload"

var users sync.Map // the last users that were loaded: map[int]*store.User

func init() {
	reload.BeforeTypeChange(users.Clear)
}
```

The rest of the program runs meanwhile, so use a lock or an atomic value. If the cache has a value again before the save is patched, hgo tries again, so the function can be called several times. The program may still restart, for another reason. If all functions registered like this take longer than two seconds together, it does. It also does if a debugger set a breakpoint in the way just then, since the values may be gone already.

A package can also keep what it knows about a type at a place that it computes from the type's address, as `goccy/go-json` did before v0.11. hgo knows that one, but **it can't see such a cache in another package**, and new code would then read or write the wrong fields. If you know of one, please [report it](https://github.com/hamdiwanis/hotgraft/issues), and empty it with `reload.BeforeTypeChange`.

### Keeping values

To keep what is in a cache, write it down in a form that doesn't depend on the type before the change, and read it with the new code after. `reload.OnPatch` calls a function then:

```go
var (
	mu    sync.Mutex
	users = map[int]*User{} // nil while hgo changes the type
	saved []byte
)

func init() {
	reload.BeforeTypeChange(save)
	reload.OnPatch(func(reload.Patch) { load() })
}

func save() {
	mu.Lock()
	defer mu.Unlock()
	if users == nil { // it can be called several times
		return
	}
	data, err := json.Marshal(users)
	if err != nil {
		log.Print(err) // the values stay, and the program restarts
		return
	}
	saved, users = data, nil
}

func load() {
	mu.Lock()
	defer mu.Unlock()
	if users == nil {
		if err := json.Unmarshal(saved, &users); err != nil {
			log.Print(err)
			users = map[int]*User{}
		}
	}
}
```

The rules of the encoding decide what happens to the values. With JSON, a new field is zero, one that is gone is dropped, a renamed one is lost unless `load` handles it, and unexported fields are not kept. Two pointers to one value become pointers to two. Between the two calls, `users` is nil: other code has to do without it and must not make a new map. If the program restarts after all, the values are gone, unless `save` writes them to a file.

### Other tools

| Tool | Changed fields |
|---|---|
| hotgraft | live, if no old value is in use. The program can [keep its values](#keeping-values) itself |
| [JRebel](https://www.jrebel.com/jrebel/learn/faq) (Java, commercial) | live. Objects that exist stay, and a new field in them is not initialized |
| [HotswapAgent](https://hotswapagent.org/) with the JetBrains Runtime (Java) | live |
| [.NET Hot Reload](https://github.com/dotnet/roslyn/blob/main/docs/wiki/EnC-Supported-Edits.md) (C#) | a new field is live, a deleted one is not |
| [Live++](https://liveplusplus.tech/docs/documentation.html) (C++, commercial) | live, if the program converts its old objects itself |
| [Visual C++ Edit and Continue](https://learn.microsoft.com/en-us/visualstudio/debugger/supported-code-changes-cpp) | not supported |
| Air, wgo and others that restart Go programs | restart |

Java and .NET can keep the old objects because their runtime knows where every reference to one is, or keeps new fields somewhere else. In Go, a pointer can lead into the middle of a value, and compiled code has the offsets of the fields, as in C++. So hotgraft doesn't convert values by itself: it patches when there are none, and restarts when there are.

## Types inside functions

A type can be declared inside a function (`type row struct{ ... }`), and several functions can use the same name. The compiler tells these types apart by number, counting through the files of the package. An edit that adds, moves or removes one gives those after it another number, so to the new code the values that the program holds would be of other types: `v.(row)` would fail, or take another function's `row`. hgo restarts then. An edit that adds the last one in the package patches live, and so does any edit that leaves the numbers alone.

## Deleted code

A function you delete stays in the process, since something may still call it. If you put it back later, hgo patches it like any other change. A type or a global that comes back with another shape restarts, as if you had changed it in one save.

## Line numbers

Patched functions have the line numbers of the file as you saved it. A function that didn't change isn't patched, also when lines were added or removed above it: in stack traces, logs and debuggers it keeps the line numbers it was compiled with, until it is patched itself or the program restarts. The function's name is always right. With [`hgo run -debug`](debugging.md) on Linux, a debugger shows the lines of the file.

## What isn't watched

- Packages outside your module or workspace: dependencies in the module cache, in `vendor`, or in a folder named by a `replace` directive. A patch is always compiled against the versions the program was built with, so editing one has no effect until the next restart, and hgo restarts on its own when a save needs the new version.
- `go.mod`, `go.sum` and `go.work`: hgo looks at them with each save of Go code.
- Files the go command ignores: names that begin with `_` or `.` (many editors keep lock files like `.#main.go`), and tests, except those that [`hgo test`](hgo-test.md) runs.
- Other files that no package embeds with `//go:embed`: configuration, or templates the program reads from disk. The program has to read those again itself, or be restarted.

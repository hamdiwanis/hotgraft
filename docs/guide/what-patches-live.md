# What patches live

hotgraft replaces **function bodies**. Anything that keeps the shape of your data the same can be patched into the running program. Anything that changes the shape of data already in memory needs a restart, and `hgo run` does that for you.

## At a glance

| Change | Result |
|---|---|
| Function and method bodies | <span class="chip live">live</span> |
| Closures, including ones created at startup (middleware, handlers) | <span class="chip live">live</span> |
| Generic functions and methods of generic types | <span class="chip live">live</span> |
| Constants (every function using one is re-patched) | <span class="chip live">live</span> |
| New functions and methods | <span class="chip live">live</span> |
| New calls into std or module packages the program never used | <span class="chip live">live</span> |
| New imports, including packages with `init` code (it runs once, as at startup) | <span class="chip live">live</span> |
| New global variables with a constant or zero value | <span class="chip live">live</span> |
| Anonymous struct types, `defer`/`recover`, new goroutines | <span class="chip live">live</span> |
| Code in any package of your module or workspace | <span class="chip live">live</span> |
| New or changed struct fields | <span class="chip restart">restart</span> |
| New globals whose value is computed (`var cache = load()`) | <span class="chip restart">restart</span> |
| Changing a global's type | <span class="chip restart">restart</span> |
| Any change in a package that uses cgo | <span class="chip restart">restart</span> |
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

## Globals and state

Patched code uses the program's own globals, so state is shared: a counter patched code increments is the same counter the rest of the program reads.

A new global with a constant or zero value (`var hits int`, `var greeting = "hi"`) is created with the patch and keeps its value across later patches.

A new global whose initial value is computed at startup (`var re = regexp.MustCompile(...)`) needs its initializer to run, which only happens at startup, so it restarts. Initialize it lazily if you want to keep patching:

```go
var re *regexp.Regexp

func matcher() *regexp.Regexp {
	if re == nil {
		re = regexp.MustCompile(`^v\d+$`)
	}
	return re
}
```

## Closures

A closure created before a patch (middleware built once at startup, say) is redirected too, as long as its captured variables stay the same. If an edit changes what a closure captures, the enclosing function is patched, and closures it already created keep the old code until they are created again.

## What isn't watched

- Packages outside your module or workspace, such as dependencies in the module cache.
- Assembly functions (`.s` files): they are never patched.
- Non-Go files, including files embedded with `//go:embed`. Restart to pick those up.

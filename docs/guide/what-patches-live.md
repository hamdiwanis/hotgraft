# What patches live

hotgraft replaces **function bodies**. Anything that keeps the shape of your data the same can be patched into the running program. Anything that changes the shape of data already in memory needs a restart, and `hgo run` does that for you.

## At a glance

| Change | Result |
|---|---|
| Function and method bodies | <span class="chip live">live</span> |
| Closures, including ones created at startup (middleware, handlers registered in `init`) | <span class="chip live">live</span> |
| Generic functions and methods of generic types | <span class="chip live">live</span> |
| Range-over-func loop bodies | <span class="chip live">live</span> |
| Constants, including ones used by other packages (the packages that import it are recompiled and patched too) | <span class="chip live">live</span> |
| New functions, including one called from another package in the same save | <span class="chip live">live</span> |
| Editing a function an earlier patch added | <span class="chip live">live</span> |
| New methods with a pointer receiver | <span class="chip live">live</span> |
| New calls into std or module packages the program never used | <span class="chip live">live</span> |
| New imports, including packages with `init` code (it runs once, as at startup) | <span class="chip live">live</span> |
| New global variables with a constant or zero value | <span class="chip live">live</span> |
| Anonymous struct types, `defer`/`recover`, new goroutines | <span class="chip live">live</span> |
| Functions that call assembly functions | <span class="chip live">live</span> |
| Code in any package of your module or workspace, including paths with a dot (`example.com/lib.v1`) | <span class="chip live">live</span> |
| A function's or method's signature (parameter, result or receiver types), even with every caller updated | <span class="chip restart">restart</span> |
| New or changed struct fields, including swapping two fields or changing a field from `*A` to `*B` | <span class="chip restart">restart</span> |
| New methods with a value receiver (they change the type's method set) | <span class="chip restart">restart</span> |
| New globals whose value is computed (`var cache = load()`) | <span class="chip restart">restart</span> |
| Changing a global's type, even to one of the same size | <span class="chip restart">restart</span> |
| Changing a global's initial value (`var limit = 10` to `20`) | <span class="chip restart">restart</span> |
| `init` functions and other package initialization code | <span class="chip restart">restart</span> |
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

The running program holds each global's current value, so changing the initial value of an existing global (`var limit = 10` to `var limit = 20`) can't take effect in it. It only applies at startup, so it restarts. The same goes for `init` functions and other package initialization code: it already ran, and a patch can't run it again. Constants are different: their values are compiled into the code that uses them, so changing one patches every function that uses it, in any package.

## Closures

A closure created before a patch (middleware built once at startup, say) is redirected too, as long as its captured variables stay the same. That includes closures created in `init`, such as handlers registered there: editing the handler's body patches live, while editing the rest of `init` restarts. If an edit changes what a closure captures, the enclosing function is patched, and closures it already created keep the old code until they are created again.

## Signatures and packages

Code compiled against one signature can't call a body built for another, so changing a function's or method's parameter, result or receiver types restarts the program, even when the same save updates every caller. If a caller isn't updated, it is a compile error, and the program keeps running.

When a package's API changes (constants, types, the types of variables, signatures, the bodies of generic functions), hgo recompiles the program's packages that import it and patches them too. A save that touches several packages is applied all together or not at all: every changed package compiles first. If one doesn't compile, nothing is patched, and the packages of that save are tried again with the next one.

## What isn't watched

- Packages outside your module or workspace, such as dependencies in the module cache.
- Assembly functions (`.s` files): they are never patched. Go functions that call them patch normally.
- Non-Go files, including files embedded with `//go:embed`. Restart to pick those up.

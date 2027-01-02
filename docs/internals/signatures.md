# Changed signatures

A function whose body changed is redirected: a jump at its entry leads every caller to the new code. That can't work if the signature changed. Whoever still calls the old function passes its arguments, and expects its results, where the old one has them, and the new one would read something else there.

So the new version becomes **another function**, which takes over the name. The old one gets no jump and keeps its code, for the calls that are under way. This is as good as a fresh build if nothing enters the old function any more once the patch is in. hgo patches the change if it can prove that, and restarts the program if not.

## The condition

Let *R* be the functions that are left behind:

- those whose signature changed;
- the wrappers that the compiler made around them, for a method promoted by embedding or a method value, since their arguments moved too;
- functions that the save removes and that call one of *R*.

The patch is right if

1. whatever refers to a function of *R*, in all code and data the program ever had, is a **direct call**, and the function that makes the call is itself in *R*, or one whose every copy the patch redirects to new code; and
2. once the redirects are written, there is a **moment at which no goroutine has a frame** of a function with such a call, in a copy from before the patch.

**Why that is enough.** Suppose that something enters a function *f* of *R* after that moment, and take the first time this happens. There are two ways into a function: an instruction that names it, or its address in memory. The address gets into memory only from code or data that refers to *f* other than by a call, which 1 rules out. So a call instruction in an old copy *c* did it, in a frame of *c*. By 2 that frame is younger than the moment, so *c* was entered after it. *c* is not in *R*, since this is the first time. Then all copies of *c* are redirected, and whoever enters one is in the new code, which calls the new *f*. That is a contradiction.

## How hgo checks it

**References.** The compiler writes a relocation for every reference to a function: in code, in the object of a function value, in an itab, in the dictionary of a generic function, in the initial value of a variable. hgo reads them in the objects of all the program's packages. A signature is part of a package's API, so every package that can name the function was compiled by the same save. The others, and the dependencies, can only name it with `go:linkname`, and hgo looks for that as well. Assembly goes through a wrapper that the compiler makes for it, which shows up as a reference.

**Callers.** For the comparison, a call of a function in *R* counts as changed, even if the machine code is the same. So all callers are among the functions to patch, and get their jump.

**Closures.** One that exists may be stored anywhere. If the new code has a [closure that can take over](how-it-works.md#_3-find-what-changed), it is redirected like a function. If not, and it can outlive the call that made it, nothing is proven, and the program restarts. If it can't, because the compiler put it on the stack, it is part of the function around it. So are the functions that the compiler makes for `go` and `defer` statements. What is deferred can run until the function that defers it returns, so that one has to be left too. For a `defer` in the body of a loop over a function (`for range seq`), that is the function around the loop.

**Methods.** The type descriptor refers to all methods of a type, and the process keeps the one it has, with the old code and the old signature. It is read when a value is converted to an interface that has the method, and when reflection looks a method up. A method with a value receiver is two functions there: the method itself, and a wrapper that takes a pointer, which is what an interface calls. Both are in *R*. hgo knows all interface types in the program and which functions look methods up by name, as for [changed method sets](how-it-works.md#_3-find-what-changed). It restarts if the type, with any versions of its methods it has had, implements an interface with the method, or if the method is exported and something looks up methods by name. Templates are an exception: they [get the new method](how-it-works.md#methods-that-templates-look-up), and count as a caller until they have left the old one. hgo keeps checking this at later saves, which can bring such an interface.

**Earlier versions.** Code that is no longer in the source can still run: in a loop that never ends, in a closure that kept its code, or as a function value made by a line that is gone. hgo remembers for the whole run what each version it replaced referred to, and applies the same rules to that.

**Running code.** The agent does the last part. It writes the redirects of all packages in one stop of the world, and after that stops the world, walks the stacks of all goroutines and looks for a frame of a caller, in any copy from before the patch. If there is one, it tries again a moment later. From the first clean look on, the old function is out of reach. If a frame is still there after half a second, the caller is probably in a loop, which would go on calling the old function for as long as the program runs, so hgo restarts it. A goroutine that has been started and has not run yet counts too: its stack begins with the function made for the `go` statement. The runtime's usual stack traces leave that one out, so the agent uses the unwinder of the garbage collector. A stack that can't be followed to its end counts as one with such a frame.

**New initial values.** Until that clean look, an old function can still start, which is harmless as long as everything it uses is as it was. A save that also [sets variables](memory-and-safety.md#writing-a-variable) is stricter, since the old function may use an element that a table no longer has. There the look at the stacks, the redirects and the new values are in the same stop of the world. If a caller is in the way in all of them, nothing is changed, and hgo restarts the program with the same reason.

**Names.** From then on the name means the new function, for this patch and all later ones. Changing the signature back doesn't bring the old code back to life: the function is loaded again, as a third one.

## What always restarts

- The function is, or once was, used as a value: stored, passed on, `go f()` or `defer f()` without arguments, a method value or a method expression.
- It is called by `main.main`, which never returns, or by code that only runs at startup, such as `init` and the initial value of a global.
- It is called by a function that is still running after half a second.
- It is a method, and an interface can reach it, or a lookup by name other than that of templates.
- It is a method whose receiver changed from a pointer to a value, or the reverse.
- It is generic, or a method of a generic type.
- Closures that it made before would keep its old code.
- A constant or type in the signature changed, and the signature itself reads the same.

`hgo patch` refuses every changed signature. It knows one package, and not what the program ran before.

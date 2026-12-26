// Package reload lets a program run code after hgo has patched it: what it
// made once at startup, such as a router, parsed templates or a cache, is
// still what the old code made, and the program can make it again.
//
//	func main() {
//		routes.Store(newRouter())
//		reload.OnPatch(func(reload.Patch) { routes.Store(newRouter()) })
//		...
//	}
//
// The package is safe to leave in: in a program that hgo did not build,
// nothing calls the functions, and nothing of hgo's agent is linked in.
package reload

import "github.com/hamdiwanis/hotgraft/internal/onpatch"

// Patch is a save that was patched into the program.
type Patch struct {
	// Funcs are the patched functions of all packages, sorted, by full name:
	// main.render, example.com/app/store.(*DB).Get.
	Funcs []string
	// Vars are the package-level variables that got an initial value: another
	// one, or that of a new variable if it is computed.
	Vars []string
}

// OnPatch registers f to be called after each save that is patched into the
// program, once for the whole save, when all of its new code is in place. It
// is not called when the program starts, nor after a restart. The returned
// function removes f again.
//
// The functions are called one after another, in the order they were
// registered, in a goroutine that is none of the program's: what they share
// with other goroutines needs a lock or an atomic value. Saves that are
// patched while they run are reported together in one more call. If f panics,
// the panic is printed to standard error and the program carries on.
//
// f can be patched like any other function, and then already the call for that
// save runs the new code. OnPatch itself is a call like any other: added to a
// function that does not run again, such as main, it registers nothing until
// the program restarts.
func OnPatch(f func(Patch)) (remove func()) {
	return onpatch.Add(func(p onpatch.Patch) { f(Patch(p)) })
}

// BeforeTypeChange registers f to be called right before a save changes the
// fields or tags of struct types in the running program, which hgo only does
// with its experimental flag -struct-fields. The returned function removes f
// again.
//
// Such a save is patched if the program has no value of the old type in use,
// and nothing that was noted about its fields; otherwise the program restarts.
// f is the chance to drop those: the entries of a cache, or what was found out
// about a type with reflect and is kept by its reflect.Type. hgo empties the
// caches of the standard library and of some common packages itself.
//
// The old code still runs when f is called, in all other goroutines, so what f
// empties needs a lock or an atomic value, and can be filled again before the
// save is patched. Then hgo tries again: f can be called several times for one
// save. The program can also restart after the call. If f panics, the panic is
// printed to standard error and hgo goes on; if all functions together take
// longer than two seconds, the program restarts.
func BeforeTypeChange(f func()) (remove func()) { return onpatch.AddBefore(f) }

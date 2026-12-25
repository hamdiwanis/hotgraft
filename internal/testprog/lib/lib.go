// Package lib is imported by package app: the agent's tests patch both at
// once.
package lib

const Name = "one"

func Get() string { return Name }

// Limit is always the number that app.Numbers has in its code.
var Limit = 1

// List refers to its strings by a number: the compiler makes a variable for
// each.
func List() []any { return []any{"a", "b"} }

func Pair[T any](x T) [2]T { return [2]T{x, x} }

type Thing struct{ N int }

func (t *Thing) Add(n int) int { t.N += n; return t.N }

// Unchanged calls code that the tests change.
func Unchanged() string { return "lib " + Get() }

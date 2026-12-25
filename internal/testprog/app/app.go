// Package app uses package lib.
package app

import "github.com/hamdiwanis/hotgraft/internal/testprog/lib"

func Get() string { return lib.Name }

func Use() string { return lib.Get() }

func Old() string { return lib.Unchanged() }

func Pairs() int { return len(lib.Pair(1)) }

func Total(t *lib.Thing) int { return t.Add(1) }

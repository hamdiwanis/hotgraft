// Package app uses package lib.
package app

import "github.com/hamdiwanis/hotgraft/internal/testprog/lib"

func Get() string { return lib.Name }

func Use() string { return lib.Get() }

func Old() string { return lib.Unchanged() }

func Pairs() int { return len(lib.Pair(1)) }

var level = 1

// Numbers returns the same number three times, whatever a patch makes of it.
func Numbers() (code, limit, lvl int) { return 1, lib.Limit, level }

// SetLevel changes the variable behind the patches' back.
func SetLevel(n int) { level = n }

func Total(t *lib.Thing) int { return t.Add(1) }

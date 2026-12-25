//go:build !linux && !darwin && !windows

package main

// debugged reports whether a debugger is attached to process pid.
func debugged(pid int) bool { return false }

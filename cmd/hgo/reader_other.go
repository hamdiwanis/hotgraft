//go:build !linux && !darwin

package main

// waitReaderGone can't tell here: hgo notices when it writes the next event.
func waitReaderGone(fd uintptr) bool { return false }

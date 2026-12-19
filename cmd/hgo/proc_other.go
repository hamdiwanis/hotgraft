//go:build !windows

package main

import "os"

// bindToHgo is a no-op outside Windows: hgo stops the program itself on the
// way out, and a killed hgo's program is reparented like any other child.
func bindToHgo(p *os.Process) error { return nil }

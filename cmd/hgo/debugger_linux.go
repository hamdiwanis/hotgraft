package main

import (
	"fmt"
	"os"
	"strings"
)

// debugged reports whether a debugger is attached to process pid.
func debugged(pid int) bool {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return false
	}
	_, tracer, ok := strings.Cut(string(status), "\nTracerPid:\t")
	return ok && !strings.HasPrefix(tracer, "0\n")
}

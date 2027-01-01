//go:build !unix

// Command replay runs on Linux and macOS only.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "replay: this needs Linux or macOS")
	os.Exit(1)
}

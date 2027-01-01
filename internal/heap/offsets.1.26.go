//go:build go1.26 && !go1.28

package heap

import "runtime"

// See offsets.1.25.go.
const allSpans = 65864

// What copies pointers uses 16 bytes of each register.
const xRegs = 400

var xRegsSize = map[string]uintptr{"amd64": 32 * 64, "arm64": 32 * 16}[runtime.GOARCH]

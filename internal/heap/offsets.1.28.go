//go:build go1.28 && !go1.29

package heap

import "runtime"

// See offsets.1.25.go.
const allSpans = 65864

// See offsets.1.26.go.
const xRegs = 368

var xRegsSize = map[string]uintptr{"amd64": 32 * 64, "arm64": 32 * 32}[runtime.GOARCH]

// Package hotgraft carries the agent's source. The hgo command embeds it so it
// can add the agent to a program's dev build without changing the program's
// files or go.mod (see cmd/hgo/devbuild.go).
package hotgraft

import "embed"

// Source holds go.mod and the agent with everything it imports on any
// platform (go list -deps ./agent, for each GOOS/GOARCH). That includes
// package reload, which programs import themselves: this copy takes the place
// of the module's version in their go.mod. hgo's own packages
// (internal/build, internal/diff) are left out. The agent has no module
// dependencies, so there is no go.sum to carry.
//
//go:embed go.mod agent internal/goloader internal/heap internal/onpatch internal/proto internal/trampoline reload
var Source embed.FS

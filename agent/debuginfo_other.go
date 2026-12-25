//go:build !linux

package agent

import (
	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

func show(*proto.View) proto.Response {
	return proto.Response{Error: "debuggers see patched functions only on Linux"}
}

func whereabouts(*goloader.CodeModule, []trampoline.Jump, []string, bool) *proto.Loaded { return nil }

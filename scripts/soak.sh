#!/bin/sh
# Week-1 soak: toggle the Render -> RenderV2 redirect FLIPS times while 8
# goroutines call Render and the GC runs in a loop. Exits non-zero on a crash.
set -eu
FLIPS=${FLIPS:-20000}
cd "$(dirname "$0")/.."
go build -gcflags=all=-l -o bin/counter ./examples/counter
GOGC=10 ./bin/counter -flip "$FLIPS" -interval 1ms -workers 8 -gc -quiet | tail -1

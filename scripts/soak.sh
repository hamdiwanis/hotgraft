#!/usr/bin/env bash
# Week-1 soak: toggle the Render -> RenderV2 redirect FLIPS times while 8
# goroutines call Render and the GC runs in a loop. Exits non-zero on a crash.
#
#   GO=go1.25.14 FLIPS=20000 ./scripts/soak.sh
set -euo pipefail
FLIPS=${FLIPS:-20000}
GO=${GO:-go}
export GOTOOLCHAIN=local
cd "$(dirname "$0")/.."
"$GO" build -gcflags=all=-l -ldflags=-checklinkname=0 -o bin/counter ./examples/counter
GOGC=10 HOTGRAFT=off ./bin/counter -flip "$FLIPS" -interval 1ms -workers 8 -gc -quiet | tail -1

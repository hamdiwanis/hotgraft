#!/bin/sh
# goloader (vendored in internal/goloader) imports the toolchain's internal
# object-file packages as cmd/objfile/*. Make them available by copying
# $GOROOT/src/cmd/internal to $GOROOT/src/cmd/objfile. Additive and idempotent.
set -eu
GO=${GO:-go}
ROOT=$(GOTOOLCHAIN=local "$GO" env GOROOT)
if [ -d "$ROOT/src/cmd/objfile" ]; then
	echo "already set up: $ROOT/src/cmd/objfile"
else
	cp -R "$ROOT/src/cmd/internal" "$ROOT/src/cmd/objfile"
	echo "created $ROOT/src/cmd/objfile"
fi

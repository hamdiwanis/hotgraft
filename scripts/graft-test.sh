#!/bin/sh
# Week-2 test: run the counter, then repeatedly rewrite the body of Render in
# examples/counter/main.go and hot-patch it into the running process.
# The source file is restored on exit.
#
#   GO=go1.25.14 ROUNDS=20 WORKERS=4 ./scripts/graft-test.sh
set -eu
cd "$(dirname "$0")/.."
GO=${GO:-go}
ROUNDS=${ROUNDS:-10}
WORKERS=${WORKERS:-4}
SRC=examples/counter/main.go
TMP=$(mktemp -d)
cp "$SRC" "$TMP/main.go.orig"
export GOTOOLCHAIN=local

"$GO" build -o bin/hotgraft ./cmd/hotgraft
"$GO" build -gcflags=all=-l -ldflags=-checklinkname=0 -o bin/counter ./examples/counter

GOGC=10 ./bin/counter -interval 20ms -workers "$WORKERS" -gc -quiet > "$TMP/counter.log" 2>&1 &
PID=$!
cleanup() {
	cp "$TMP/main.go.orig" "$SRC"
	kill "$PID" 2>/dev/null || true
}
trap cleanup EXIT
sleep 0.5

# Each variant is one body for Render. They write a host global, call a host
# function, add a new closure, and allocate under GC pressure.
body() {
	case $(( $1 % 4 )) in
	0) echo 'renders.Add(1); return fmt.Sprintf("vA%d tick=%d renders=%d mood=%s", '"$1"', s.Ticks, renders.Load(), mood(s.Ticks))' ;;
	1) echo 'double := func(n int) int { return n * 2 + '"$1"' }; return fmt.Sprintf("vB%d double=%d", '"$1"', double(s.Ticks))' ;;
	2) echo 'parts := make([]string, 0, 16); for i := 0; i < 16; i++ { parts = append(parts, fmt.Sprintf("%d", i*'"$1"')) }; return "vC'"$1"' " + strings.Join(parts, ",")' ;;
	3) echo 'm := map[string]int{"a": s.Ticks}; for k, v := range s.Seen { m[k] = v }; return fmt.Sprintf("vD%d keys=%d", '"$1"', len(m))' ;;
	esac
}

i=1
while [ "$i" -le "$ROUNDS" ]; do
	B=$(body "$i")
	python3 - "$SRC" "$B" <<'PY'
import re, sys
path, body = sys.argv[1], sys.argv[2]
s = open(path).read()
s = re.sub(r"(// hotgraft:body\n).*?(\n\t// hotgraft:end)", lambda m: m.group(1) + "\t" + body + m.group(2), s, flags=re.S)
open(path, "w").write(s)
PY
	./bin/hotgraft patch -pid "$PID" -funcs main.Render -go "$GO" ./examples/counter | tail -1
	sleep 0.3
	kill -0 "$PID" || { echo "counter died after round $i"; cp "$TMP/counter.log" "${CRASHLOG:-/dev/null}"; grep -m1 -B2 -A12 -E "^(fatal|panic|runtime: |unexpected)" "$TMP/counter.log"; exit 1; }
	i=$((i + 1))
done

kill -INT "$PID"
wait "$PID" || true
grep -v '^v1 ' "$TMP/counter.log" | tail -8

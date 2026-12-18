#!/bin/sh
# Week-2 test: run the counter, then repeatedly rewrite the body of Render in
# examples/counter/main.go and hot-patch it into the running process.
# The source file is restored on exit.
#
#   GO=go1.25.14 ROUNDS=20 WORKERS=4 ./scripts/graft-test.sh
#   DURATION=600 PAUSE=0.2 ./scripts/graft-test.sh   # soak: patch for 10 minutes
set -eu
cd "$(dirname "$0")/.."
GO=${GO:-go}
ROUNDS=${ROUNDS:-10}
WORKERS=${WORKERS:-4}
DURATION=${DURATION:-0}
PAUSE=${PAUSE:-0.3}
END=$(( $(date +%s) + DURATION ))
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
while if [ "$DURATION" -gt 0 ]; then [ "$(date +%s)" -lt "$END" ]; else [ "$i" -le "$ROUNDS" ]; fi; do
	B=$(body "$i")
	python3 - "$SRC" "$B" <<'PY'
import re, sys
path, body = sys.argv[1], sys.argv[2]
s = open(path).read()
s = re.sub(r"(// hotgraft:body\n).*?(\n\t// hotgraft:end)", lambda m: m.group(1) + "\t" + body + m.group(2), s, flags=re.S)
open(path, "w").write(s)
PY
	OUT=$(./bin/hotgraft patch -pid "$PID" -funcs main.Render -go "$GO" ./examples/counter | tail -1)
	if [ "$DURATION" -gt 0 ]; then
		[ $((i % 100)) -eq 0 ] && echo "round $i: $OUT, rss $(ps -o rss= -p "$PID") KiB"
	else
		echo "$OUT"
	fi
	sleep "$PAUSE"
	kill -0 "$PID" || { echo "counter died after round $i"; cp "$TMP/counter.log" "${CRASHLOG:-/dev/null}"; grep -m1 -B2 -A12 -E "^(fatal|panic|runtime: |unexpected)" "$TMP/counter.log"; exit 1; }
	i=$((i + 1))
done

echo "rounds: $((i - 1)), final rss: $(ps -o rss= -p "$PID") KiB"
kill -INT "$PID"
n=0
while kill -0 "$PID" 2>/dev/null && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
if kill -0 "$PID" 2>/dev/null; then
	echo "counter did not exit within 10s of SIGINT; goroutine dump:"
	kill -QUIT "$PID"; sleep 1
	cp "$TMP/counter.log" "${CRASHLOG:-/dev/null}"
	grep -B2 -A6 "main.Render" "$TMP/counter.log" | head -40
	exit 1
fi
grep -v '^v1 ' "$TMP/counter.log" | tail -8

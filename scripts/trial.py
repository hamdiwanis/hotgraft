#!/usr/bin/env python3
"""Try typical edits on examples/server under `hgo run`.

For each edit: apply it, wait for hotgraft's verdict (patched, restarted,
refused, not noticed), check the HTTP response shows the change, check the
visit count survived, then revert. Prints a table and writes it as markdown.

    GO=go1.25.14 ./scripts/trial.py [out.md]
"""
import json, os, re, subprocess, sys, time, urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
APP = os.path.join(ROOT, "examples/server")
GO = os.environ.get("GO", "go")
PORT = os.environ.get("PORT", "8097")
BASE = f"http://127.0.0.1:{PORT}"
LOG = os.path.join(os.environ.get("TMPDIR", "/tmp"), f"hotgraft-trial-{os.getpid()}.log")


def get(path, headers=False):
    try:
        with urllib.request.urlopen(BASE + path, timeout=3) as r:
            body = r.read().decode()
            return (body, dict(r.headers)) if headers else body
    except Exception as e:  # noqa: BLE001
        return (f"ERR {e}", {}) if headers else f"ERR {e}"


def stats():
    try:
        return json.loads(get("/stats"))
    except Exception:  # noqa: BLE001
        return {}


def visits(name="alice"):
    m = re.search(r"visit (\d+)", get(f"/hello?name={name}"))
    return int(m.group(1)) if m else None


# Each edit: name, file, [(old, new)], check(), and what we hope for.
EDITS = [
    ("method body (string literal)", "main.go",
     [('"%s, %s! (visit %d)\\n"', '"%s, %s!! (visit %d)\\n"')],
     lambda: "!!" in get("/hello?name=bob"), "patch"),
    ("constant used by a method", "main.go",
     [('const greeting = "hello"', 'const greeting = "hi"')],
     lambda: get("/hello?name=bob").startswith("hi,"), "patch"),
    ("closure in middleware", "main.go",
     [("\t\tstart := time.Now()\n", '\t\tstart := time.Now()\n\t\tw.Header().Set("X-Hot", "1")\n')],
     lambda: get("/health", headers=True)[1].get("X-Hot") == "1", "patch"),
    ("generic function", "util.go",
     [("\tif len(keys) > n {", "\tn = 1\n\tif len(keys) > n {")],
     lambda: len(stats().get("top") or []) == 1, "patch"),
    ("method of a generic type", "util.go",
     [("if len(r.items) > r.max {", "for len(r.items) > 2 {")],
     lambda: [get("/hello?name=x%d" % i) for i in range(4)] and len(stats().get("recent") or []) <= 2, "patch"),
    ("function in a second file", "util.go",
     [('w.Write([]byte("ok\\n"))', 'w.Write([]byte("ok!\\n"))')],
     lambda: get("/health") == "ok!\n", "patch"),
    ("new helper function", "util.go",
     [('import (\n\t"net/http"', 'import (\n\t"net/http"\n\t"strings"'),
      ("func sum(", "func shout(s string) string { return strings.ToUpper(s) }\n\nfunc sum(")],
     None, "no change"),  # unused until called: nothing to patch yet
    ("call a new helper", "main.go",
     [('\t\tname = "world"\n\t}\n', '\t\tname = "world"\n\t}\n\tname = loud(name)\n'),
      ("func logging(", "func loud(s string) string { return s + \"!\" }\n\nfunc logging(")],
     lambda: "bob!!" in get("/hello?name=bob"), "patch"),
    ("std function the program never called", "main.go",
     [('"net/http"\n\t"sync"', '"net/http"\n\t"strings"\n\t"sync"'),
      ('\t\tname = "world"\n\t}\n', '\t\tname = "world"\n\t}\n\tname = strings.Title(name)\n')],
     lambda: "Bob!" in get("/hello?name=bob"), "patch"),
    ("std package the program never imported", "util.go",
     [('import (\n\t"net/http"', 'import (\n\t"crypto/sha1"\n\t"fmt"\n\t"net/http"'),
      ('w.Write([]byte("ok\\n"))', 'fmt.Fprintf(w, "ok %x\\n", sha1.Sum([]byte("ok")))')],
     lambda: get("/health").startswith("ok 7a85"), "patch"),
    ("std package with init code the program never linked", "util.go",
     [('import (\n\t"net/http"', 'import (\n\t"encoding/csv"\n\t"net/http"'),
      ('w.Write([]byte("ok\\n"))', 'cw := csv.NewWriter(w)\n\tcw.Write([]string{"ok", "csv"})\n\tcw.Flush()')],
     lambda: get("/health") == "ok,csv\n", "restart"),
    ("function in a subpackage", "store/store.go",
     [("\t\tm[k] = v\n\t}\n\treturn m", "\t\tm[k] = v\n\t}\n\tm[\"hot\"] = 999\n\treturn m")],
     lambda: "hot" in (stats().get("top") or []), "patch"),
    ("method called through an interface (subpackage)", "store/store.go",
     [("s.counts[key]++", "s.counts[key] += 10")],
     lambda: (lambda a, b: a is not None and b is not None and b - a == 10)(visits("q"), visits("q")), "patch"),
    ("background goroutine's per-tick method", "main.go",
     [("\ts.ticks++\n", "\ts.ticks += 100\n")],
     lambda: (lambda a: time.sleep(1.3) or stats().get("ticks", 0) - a >= 100)(stats().get("ticks", 0)), "patch"),
    ("anonymous struct type in a handler", "main.go",
     [('Recent []string `json:"recent"`\n\t}{', 'Recent []string `json:"recent"`\n\t\tHot    bool     `json:"hot"`\n\t}{'),
      ("Recent: s.recent.Items(),\n\t}", "Recent: s.recent.Items(),\n\t\tHot:    true,\n\t}")],
     lambda: stats().get("hot") is True, "patch"),
    ("new method on an existing type", "main.go",
     [("Uptime: time.Since(s.started).Round(time.Second).String(),", "Uptime: s.uptime(),"),
      ("// tick runs", "func (s *Server) uptime() string { return \"up \" + time.Since(s.started).Round(time.Second).String() }\n\n// tick runs")],
     lambda: str(stats().get("uptime", "")).startswith("up "), "patch"),
    ("goroutine started from a handler", "main.go",
     [("\ts.recent.Push(name)\n", "\ts.recent.Push(name)\n\tgo func() { s.mu.Lock(); s.ticks += 1000; s.mu.Unlock() }()\n")],
     lambda: (lambda a: get("/hello?name=bob") and time.sleep(0.2) or stats().get("ticks", 0) - a >= 1000)(stats().get("ticks", 0)), "patch"),
    ("defer/recover added to a handler", "main.go",
     [("\tname := r.URL.Query().Get(\"name\")\n", "\tdefer func() {\n\t\tif e := recover(); e != nil {\n\t\t\tfmt.Fprintln(w, \"recovered:\", e)\n\t\t}\n\t}()\n\tif r.URL.Query().Get(\"name\") == \"boom\" {\n\t\tpanic(\"boom\")\n\t}\n\tname := r.URL.Query().Get(\"name\")\n")],
     lambda: "recovered: boom" in get("/hello?name=boom"), "patch"),
    ("function signature change (all callers in package)", "util.go",
     [("func sum(m map[string]int) int {\n\tt := 0", "func sum(m map[string]int, base int) int {\n\tt := base")],
     None, "error"),  # caller not yet updated: compile error expected
    ("new struct field", "main.go",
     [("\tticks   int\n", "\tticks   int\n\thits    int\n")],
     lambda: get("/health") == "ok\n", "restart"),
    ("new global variable (initializer would not run)", "util.go",
     [("func health(", "var banner = \"ok\\n\"\n\nfunc health("),
      ('w.Write([]byte("ok\\n"))', "w.Write([]byte(banner))")],
     lambda: get("/health") == "ok\n", "restart"),
    ("compile error", "util.go",
     [('w.Write([]byte("ok\\n"))', "w.Write(nope)")],
     None, "error"),
]


class Log:
    def __init__(self, path):
        self.f = open(path, "a+")
        self.f.seek(0, 2)

    def wait(self, pats, timeout=20):
        """Wait for a line matching any of pats; return it (or None)."""
        end, buf = time.time() + timeout, ""
        while time.time() < end:
            line = self.f.readline()
            if not line:
                time.sleep(0.02)
                continue
            for p in pats:
                if re.search(p, line):
                    return line.strip()
        return None


VERDICTS = [r"function\(s\) live", r"restarting", r"no function bodies changed", r"^hgo: (?!building|watching)"]


def classify(line):
    if line is None:
        return "not noticed", ""
    if "live" in line:
        return "patched", line.split(":", 1)[1].strip()
    if "restarting" in line:
        return "restart", ""
    if "no function bodies" in line:
        return "no change", ""
    return "refused", line[len("hgo: "):][:160]


def edit(path, pairs, undo=False):
    p = os.path.join(APP, path)
    s = open(p).read()
    for old, new in pairs:
        a, b = (new, old) if undo else (old, new)
        if s.count(a) != 1:
            raise SystemExit(f"edit not unique in {path}: {a!r}")
        s = s.replace(a, b)
    tmp = p + ".tmp"
    with open(tmp, "w") as f:
        f.write(s)
    os.replace(tmp, p)  # one atomic save, like most editors


def main():
    out = sys.argv[1] if len(sys.argv) > 1 else None
    originals = {}
    for d, _, files in os.walk(APP):
        for f in files:
            if f.endswith(".go"):
                originals[os.path.join(d, f)] = open(os.path.join(d, f)).read()
    hg = os.path.join(ROOT, "bin/hgo")
    subprocess.run([GO, "build", "-o", hg, "./cmd/hgo"], cwd=ROOT, check=True,
                   env={**os.environ, "GOTOOLCHAIN": "local"})
    logf = open(LOG, "w")
    proc = subprocess.Popen([hg, "run", "-go", GO, "./examples/server", "-addr", "127.0.0.1:" + PORT],
                            cwd=ROOT, stdout=logf, stderr=subprocess.STDOUT,
                            env={**os.environ, "GOTOOLCHAIN": "local"})
    log = Log(LOG)
    rows = []
    try:
        if not log.wait([r"watching"], 60):
            raise SystemExit("server did not start; see " + LOG)
        time.sleep(0.3)
        for name, path, pairs, check, hope in EDITS:
            before = visits()
            edit(path, pairs)
            verdict, detail = classify(log.wait(VERDICTS, 20 if hope != "restart" else 40))
            if verdict == "restart":
                log.wait([r"watching"], 60)
                time.sleep(0.3)
            works = check() if (check and verdict in ("patched", "restart")) else None
            after = visits()
            if verdict == "restart":
                state = "lost (restart)"
            elif before is not None and after is not None and after > before:
                state = "kept"
            else:
                state = f"? ({before}->{after})"
            edit(path, pairs, undo=True)
            back, _ = classify(log.wait(VERDICTS, 40))
            if back == "restart":
                log.wait([r"watching"], 60)
                time.sleep(0.3)
            ok = (verdict == "patched" and works is not False) if hope == "patch" else (
                verdict == hope or (hope == "error" and verdict == "refused") or
                (hope == "restart" and verdict == "restart" and works))
            rows.append((name, hope, verdict, "" if works is None else ("yes" if works else "NO"), state, back, detail, ok))
            print(f"{'ok ' if ok else 'GAP'} {name}: {verdict} works={works} state={state} revert={back} {detail}", flush=True)
    finally:
        proc.send_signal(2)
        try:
            proc.wait(10)
        except subprocess.TimeoutExpired:
            proc.kill()
        for p, src in originals.items():
            if open(p).read() != src:
                open(p, "w").write(src)
    good = sum(r[-1] for r in rows)
    print(f"\n{good}/{len(rows)} as hoped; log: {LOG}")
    if out:
        with open(out, "w") as f:
            f.write("| Edit | Hoped | Result | Change visible | State | Revert | Detail |\n|---|---|---|---|---|---|---|\n")
            for r in rows:
                f.write("| " + " | ".join(str(x).replace("|", "\\|") for x in r[:7]) + " |\n")
            f.write(f"\n{good}/{len(rows)} as hoped.\n")
    if good < len(rows):
        sys.exit(1)


if __name__ == "__main__":
    main()

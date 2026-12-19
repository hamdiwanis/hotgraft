"""Renders docs/public/demo.gif: a scripted replay of hgo patching
examples/server (output and timings from a real run). Each frame is
frame.html drawn by headless Chrome; ffmpeg makes the GIF.

    python3 docs/demo/make.py   # needs Google Chrome and ffmpeg

Update the hgo lines below when hgo's output changes.
"""
import json, os, shutil, subprocess, tempfile, urllib.parse, hashlib, concurrent.futures as cf
HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
D = tempfile.mkdtemp(prefix="hotgraft-demo-")
CHROME = os.environ.get("CHROME", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
src = open(REPO + "/examples/server/main.go").read().split("\n")[18:44]
FPS, DUR = 12, 19.5
CURL_ROWS, HGO_ROWS = 12, 9

# Edits: (start, old, new, patch ms)
edits = [(4.2, "hello", "howdy", 57), (10.4, "howdy", "hey there", 44)]
DEL, TYPE = 0.07, 0.09

def editor_at(t):
    word, editing, dirty, caret = "hello", False, False, False
    events = []  # times when greeting switches in the program
    for start, old, new, ms in edits:
        t_del_end = start + DEL * len(old)
        t_type_end = t_del_end + TYPE * len(new)
        t_save = t_type_end + 0.35
        t_live = t_save + 0.25 + ms / 1000
        events.append((t_live, new, ms))
        if t >= start:
            if t < t_del_end:
                word = old[: len(old) - int((t - start) / DEL)]
            elif t < t_type_end:
                word = new[: int((t - t_del_end) / TYPE)]
            else:
                word = new
            editing = t < t_save + 0.6
            dirty = t < t_save
            caret = t < t_save + 0.6
    return word, editing, dirty, caret, events

def state(t):
    word, editing, dirty, caret, events = editor_at(t)
    line = 'const greeting = "' + word + ("¦" if caret else "") + '"'
    code = "\n".join([line] + src[1:])
    hgo = [["cmd", "$ hgo run ./examples/server"]]
    if t >= 0.4: hgo.append(["step", "building ./examples/server"])
    if t >= 1.6: hgo.append(["plain", "listening on http://127.0.0.1:8090"])
    if t >= 1.8: hgo.append(["ready", "watching ./examples/server · 2 packages · pid 41210"])
    live = [e for e in events if t >= e[0]]
    for i, (_, _, ms) in enumerate(live):
        hgo.append(["donenew" if i == len(live) - 1 else "done", "patched main.(*Server).handleHello · %dms" % ms])
    hgo = hgo[-HGO_ROWS:]
    curl = []
    n = 0
    k = 2.2
    greeting, hot_visits = "hello", set()
    while k <= t:
        n += 1
        g = "hello"
        for tl, new, _ in events:
            if k >= tl: g = new
        if g != greeting:
            hot_visits.add(n)
            greeting = g
        curl.append((n, "%s, gopher! (visit %d)" % (g, n)))
        k += 0.6
    rows = []
    for i, (v, text) in enumerate(curl[-CURL_ROWS:]):
        kind = "hot" if v in hot_visits else ("last" if v == curl[-1][0] else "old")
        rows.append([kind, text])
    return {"code": code, "editing": editing, "dirty": dirty, "caret": caret,
            "hgo": hgo, "curl": [["cmd", "$ while :; do curl -s :8090/hello?name=gopher; done"]] + rows}

frames = [state(i / FPS) for i in range(int(DUR * FPS))]
os.makedirs(D + "/png", exist_ok=True)
uniq = {}
order = []
for f in frames:
    key = hashlib.sha1(json.dumps(f, sort_keys=True).encode()).hexdigest()[:12]
    uniq.setdefault(key, f)
    order.append(key)

def shoot(item):
    key, f = item
    out = "%s/png/%s.png" % (D, key)
    if os.path.exists(out): return
    url = "file://%s/frame.html#%s" % (HERE, urllib.parse.quote(json.dumps(f)))
    subprocess.run([CHROME, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--force-device-scale-factor=1",
                    "--window-size=1200,624", "--screenshot=" + out, url], check=True, capture_output=True)

with cf.ThreadPoolExecutor(6) as ex:
    list(ex.map(shoot, uniq.items()))
# concat list with durations
with open(D + "/list.txt", "w") as fh:
    runs = []
    for key in order:
        if runs and runs[-1][0] == key: runs[-1][1] += 1
        else: runs.append([key, 1])
    for key, cnt in runs:
        fh.write("file 'png/%s.png'\nduration %.4f\n" % (key, cnt / FPS))
    fh.write("file 'png/%s.png'\n" % runs[-1][0])
out = os.path.join(REPO, "docs", "public", "demo.gif")
subprocess.run(["ffmpeg", "-v", "error", "-y", "-f", "concat", "-safe", "0", "-i", D + "/list.txt", "-vf",
                "fps=12,split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle",
                out], check=True)
shutil.rmtree(D)
print("%s: %d frames, %d distinct" % (out, len(frames), len(uniq)))

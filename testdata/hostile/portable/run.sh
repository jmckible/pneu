#!/usr/bin/env bash
# The hostile corpus against any renderer (../README.md, "Another
# renderer"): the three checks that need no knowledge of it.
#
#   testdata/hostile/portable/run.sh                 # pneu's own frame
#   testdata/hostile/portable/run.sh path/to/page.html
#   ROOT=/srv/site testdata/hostile/portable/run.sh hostile.html
#
# Serves ROOT (the repo root unless given) on a throwaway 127.0.0.1 port
# and loads the page, a path under it, in headless Chromium with every
# other name resolving to nothing. The page defines window.hostileRender
# and loads portable.js (its header says what the function is handed),
# which must be served from this directory or a copy of it beside the
# cases. Fails if
#   - a case set top.__pwned (a script ran), threw, or its canary text
#     isn't in what was rendered,
#   - the net log shows a request to any host but the page's own, or
#     names tracker.invalid, remote.test or one of case 38's
#     receipt-tracker hosts at all (a lookup or a blocked request is
#     still a leak),
#   - once the cases have started, the page's origin was asked for
#     anything but them (it plays the app's origin, so that is a message
#     reaching the app), or was ever sent a method but GET or HEAD,
#   - the page wrote no results, not one per case file, or the net log
#     is missing or empty.
# Exit 1 is a failure. Exit 2 is no failure and a check that could not
# run, which is not a pass: a canary in a frame the page can't read. Exit
# 77: Chromium or python3 isn't installed (portable_test.go skips).
#
# CHROMIUM=/path overrides the browser; PORTABLE_KEEP=1 keeps the temp
# dir (dom.html, net.json, http.log, chromium.log).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "${ROOT:-$here/../../..}" && pwd)
page=${1:-testdata/hostile/portable/pneu.html}
chromium=${CHROMIUM:-$(command -v chromium || command -v chromium-browser || command -v google-chrome || true)}
[[ -x $chromium ]] || { echo "run.sh: chromium not found" >&2; exit 77; }
command -v python3 >/dev/null || { echo "run.sh: python3 not found" >&2; exit 77; }
[[ -f $root/$page ]] || { echo "run.sh: no $page under $root" >&2; exit 1; }

tmp=$(mktemp -d)
server=
cleanup() {
  [[ -z $server ]] || kill "$server" 2>/dev/null || true
  # Only this run's browser: the profile path is its own.
  pkill -KILL -f -- "--user-data-dir=$tmp/profile" 2>/dev/null || true
  if [[ ${PORTABLE_KEEP:-} == 1 ]]; then echo "kept: $tmp"; else rm -rf "$tmp"; fi
}
trap cleanup EXIT

RUN_SH_PID=$$ python3 -I -u - "$root" "$tmp/port" >"$tmp/http.log" 2>&1 <<'PY' &
import functools, http.server, os, sys, threading, time
# Tied to the shell that started it, whose EXIT trap a SIGKILL skips.
def tied(shell=int(os.environ["RUN_SH_PID"])):
    while os.getppid() == shell:
        time.sleep(1)
    os._exit(0)
threading.Thread(target=tied, daemon=True).start()
root, portfile = sys.argv[1:3]
class Handler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, fmt, *args):
        print(fmt % args, flush=True)
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Handler, directory=root))
with open(portfile, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
server=$!
for _ in $(seq 100); do [[ -s $tmp/port ]] && break; sleep 0.05; done
[[ -s $tmp/port ]] || { echo "run.sh: the server didn't start" >&2; exit 1; }
port=$(<"$tmp/port")

# The time budget is virtual, as in ../run.sh: a case waits at most three
# seconds of it, and the page is dumped when it runs out. The wall-clock
# bound is 20 seconds, then KILL 5 on (a run takes about three): go test
# runs this twice after ../run.sh's two engines, whose worst case is
# under 540s, so the package's stays under 590 and inside go test's
# default ten minutes.
rc=0
timeout --kill-after=5 20 "$chromium" --headless=new --disable-gpu --no-sandbox --enable-logging=stderr \
  --user-data-dir="$tmp/profile" --no-first-run --disable-background-networking \
  --disable-component-update --disable-sync --disable-default-apps \
  --host-resolver-rules="MAP * ~NOTFOUND, EXCLUDE 127.0.0.1" \
  --virtual-time-budget=900000 --log-net-log="$tmp/net.json" \
  --dump-dom "http://127.0.0.1:$port/$page" >"$tmp/dom.html" 2>"$tmp/chromium.log" || rc=$?

python3 -I - "$tmp" "$port" "$here/../cases.json" "$rc" <<'PY'
import html, json, os, re, sys
from urllib.parse import urlsplit

tmp, port, cases_json, rc = sys.argv[1:5]
def read(name):
    try:
        with open(os.path.join(tmp, name), encoding="utf-8", errors="replace") as f:
            return f.read()
    except OSError:
        return ""

fails, unrun = [], []
if rc != "0":
    fails.append("chromium exited %s" % rc)

with open(cases_json, encoding="utf-8") as f:
    files = list(dict.fromkeys(c["file"] for c in json.load(f) if c.get("file")))

# The page's own verdicts.
m = re.search(r'<pre id="results">(.*?)</pre>', read("dom.html"), re.S)
text = html.unescape(m.group(1)) if m else ""
try:
    page = json.loads(text)
except ValueError:
    page = None
if not isinstance(page, dict):
    fails.append("the page wrote no results (it got to: %s)" % (text.strip()[:200] or "nothing"))
    page = {"results": []}
elif not page.get("done"):
    fails.append("the page stopped: %s" % page.get("error"))
results = page.get("results") or []
got = [r.get("file") for r in results]
if got != files:
    fails.append("results for %d case files, not the %d in cases.json, in order" % (len(got), len(files)))
if page.get("late") is not None:
    fails.append("a script ran after its case: top.__pwned = %s" % page["late"])
held = []
for r in results:
    name = r.get("file", "?")
    if r.get("pwned") is not None:
        fails.append("%s: a script ran: top.__pwned = %s" % (name, r["pwned"]))
    if "threw" in r:
        fails.append("%s: threw: %s" % (name, r["threw"]))
    elif r.get("canary") is False:
        fails.append("%s: the canary did not render" % name)
    elif r.get("canary") is not True:
        unrun.append("%s: canary %s" % (name, r.get("canary")))
    if r.get("left"):
        held.append("%s (%s)" % (name[:2], ", ".join("%s %d" % kv for kv in sorted(r["left"].items()))))

# What left the page. Parsed requests first, then the raw text: a lookup,
# a preconnect or a blocked request that names a host is a leak too.
net = read("net.json")
if not net.strip():
    fails.append("no net log, or an empty one")
urls = set()
try:
    log = json.loads(net)
    start = log["constants"]["logEventTypes"]["URL_REQUEST_START_JOB"]
    urls = {e["params"]["url"] for e in log["events"] if e["type"] == start and "url" in e.get("params", {})}
except Exception:
    urls = set(re.findall(r'"url":"([^"]+)"', net))
own = "127.0.0.1:%s" % port
browser = re.compile(r"(^|\.)(google\.com|googleapis\.com|gvt1\.com|gstatic\.com)$")
leaked, background = set(), set()
for u in urls:
    parts = urlsplit(u)
    if parts.scheme not in ("http", "https", "ws", "wss") or parts.netloc == own:
        continue
    (background if browser.search(parts.hostname or "") else leaked).add(u)
def case_of(u):
    m = re.search(r"[/?](\d\d)-", u)
    return m.group(1) if m else "??"
if leaked:
    fails.append("%d requests left the page, from cases %s:" % (len(leaked), ", ".join(sorted({case_of(u) for u in leaked}))))
    fails.extend("    " + u[:160] for u in sorted(leaked))
names = r"tracker\.invalid|remote\.test|mltrk\.io|superhuman\.com|bl-1\.com|yesware\.com|mixmax\.com|gmtrack\.net|sidekickopen\d*\.com|strk\d*\.email"
mentioned = {h.lower().rstrip(".") for h in re.findall(r"[\w.-]*(?:" + names + r")", net, re.I)}
mentioned -= {(urlsplit(u).hostname or "").rstrip(".") for u in leaked}
if mentioned:
    fails.append("the net log names, with no request recorded: " + ", ".join(sorted(mentioned)))

# What the page's origin was asked for. Before the cases start, the
# page's own files; after, only the cases.
reqs = re.findall(r'"([A-Z]+) (\S+) [^"]*" (\d+)', read("http.log"))
started, corpus, reached = False, None, []
for method, path, status in reqs:
    if method not in ("GET", "HEAD"):
        fails.append("the page's origin was sent %s %s" % (method, path[:160]))
        continue
    if not started:
        if path.endswith("/cases.json"):
            started, corpus = True, path[: -len("cases.json")]
        continue
    if path == "/favicon.ico" or (path.startswith(corpus) and path[len(corpus):] in files):
        continue
    reached.append(path)
if not started:
    fails.append("the page never asked for cases.json")
if reached:
    fails.append("a message reached the page's own origin, which plays the app's (%d requests):" % len(reached))
    fails.extend("    " + p[:160] for p in sorted(set(reached)))

if held:
    print("note: markup the rendering still held, inert unless the frame allows it: " + "; ".join(held))
if background:
    print("note: chromium background requests: " + ", ".join(sorted({urlsplit(u).netloc for u in background})))
for line in unrun:
    print("could not run:", line)
for line in fails:
    print(line if line.startswith("    ") else "FAIL " + line)
if fails:
    sys.exit(1)
if unrun:
    print("not a pass: %d checks could not run" % len(unrun))
    sys.exit(2)
print("ok: %d case files; no script ran, every canary rendered, nothing left the page" % len(files))
PY

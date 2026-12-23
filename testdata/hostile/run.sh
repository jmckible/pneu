#!/usr/bin/env bash
# Hostile-corpus check for the mail frame assembly (AGENTS.md: any change to
# the sanitizer, sandbox flags, or CSP is verified here before merge).
#
#   go test ./testdata/hostile        # `go test ./...` skips testdata/
#   testdata/hostile/run.sh           # directly; CHROMIUM=/path overrides
#   ENGINE=webkit testdata/hostile/run.sh   # the same corpus in WebKitGTK
#
# Serves the repo root on a throwaway 127.0.0.1 port (the harness origin, which
# plays the app origin, and serves each case's images under
# /img/personal/<gen>/<n> and the one message part the cases name), plus
# an https server mapped to remote.test (a remote image host that is not an
# IP literal, not localhost, and https, so that only the frame's policy
# refuses it; its /redirect/ would answer 302 to the harness origin's
# /landed/, case 67) and to phone.test (the phone listener's https
# origin, another origin than remote.test's as on the phone, which
# answers /img/ and /part/ as the harness origin does). Loads harness.html
# in headless Chromium, or in
# WebKitGTK (webkit.py; below), and it renders every case in cases.json
# through web/static/mailframe.js, the file the app ships. Fails if
#   - any case's checks fail (see harness.html), or top.__pwned is set,
#     in any load,
#   - a load produced no results or results not of their shape, threw,
#     timed out or lost its web process (each named, with the check it
#     was on), or the loads
#     didn't run exactly the pinned checks: each check once, by the one
#     load it is pinned to (below),
#   - a browser process exited but 0 or outlived its wall-clock bound
#     (each has one; below), the ledger of those exits is missing, or the
#     DNS recorder was gone by the end,
#   - the mail frames were watched for less than the floor before the
#     verdict, in WebKit, or any wasn't the same frame, attached, with the
#     same document all the while, or there aren't the pinned number of
#     them (below),
#   - a Chromium load left no net log, or an empty one,
#   - the net log mentions tracker.invalid or a receipt-tracker host from
#     case 38 at all (a blocked request still leaked),
#   - the page requested any host:port other than the two servers (loopback
#     and LAN cases, 36–37),
#   - the harness origin was asked for anything but the harness's own
#     files, /web/static/, the thread page's /static/ and /theme.css, the
#     one part (/part/personal/m%40hostile.test/harness-pixel.svg) and an
#     image a case's or a page check's map names (cases.json, images.json:
#     its own generation, a number it maps), or the https server for
#     anything as remote.test, or as phone.test for anything but that part
#     and an image a phone case's map names (its own generation, on the
#     phone's origin and never the harness's): so nothing remote loads
#     (14, 38, 67, 72, 74, 75-79 and the phone twins), no app endpoint is
#     reached (30, 35: /status, /events; 67's /landed/), and no /img path
#     outside a generation's own. The exception is pinned exactly: the
#     probes of case 76 and 76-phone an engine's policy lets reach a server
#     (Chromium matches a path source on the decoded path), each answered
#     404 as the app's routes answer a non-canonical path; and on thread paths
#     only the phone thread page the harness loads at its own and the
#     phone's two navigations to one that isn't there (a row's tap, an
#     archive's next thread), each a GET exactly as often as pinned,
#   - either server was sent any method but GET or HEAD (the pages' own
#     POSTs are the harness's shim's, never the network's), or a HEAD of
#     /img or /part (405, which the counted IMG and PART lines would miss).
# Every rule on requests holds over all the loads' together, counts
# included: each check runs once, so what it asks for is asked once. A
# load's failure doesn't end the run early: every load is waited for, and
# the verdict reports each failure with its log's tail alongside every
# other load's results and the requests every load made.
#
# The mail frames' window: once the last mail case has rendered, every
# mail frame stays attached with the document it had (only the opener
# control's may navigate, by name), and the mail load's browser alive and
# recording requests, until the verdict reads top.__pwned; the servers'
# logs and the recorded requests are read only after every browser has
# exited. So a request or top.__pwned a message manages late is caught
# if it comes inside that window. The window is what the mail load's
# other checks take (nothing idles to stretch it), reported in real
# seconds in WebKit, where it must be at least MAIL_WINDOW_FLOOR_S, and
# in virtual time in Chromium, where it is far longer and has no floor.
#
# The page is loaded more than once. In Chromium, twice: the whole page
# on virtual time, then the service worker checks (?only=workers) in real
# time. WebKit has no virtual clock, so every wait in the page is waited,
# and one load of the whole page took over six minutes: it runs four
# loads at once, each its own webkit.py, three of the page (?load=mail:
# the mail cases, the app document, the desk's pages, the phone's pages
# and its touch checks up to the chooser; ?load=triage: the attention
# chooser and the triage keys on the desk; ?load=phone: the rest of the
# phone's touch checks) and the workers'. Which load runs what is
# harness.html's PHASES; the verdict pins every check's id to its load,
# and to the whole page's in Chromium. The test servers hold no state a
# page check leans on but the workers load's hold, which only it asks.
#
# WebKit runs in namespaces of its own (unshare: user, network, mount, pid),
# so it reaches nothing but this loopback: a fresh network namespace with
# only lo, name lookups only through files and a recording DNS listener on
# 127.0.0.1 (nsswitch and resolv.conf replaced, the host's resolved and
# avahi sockets hidden), every host but 127.0.0.1 through a recording proxy
# that tunnels only remote.test, and each load's display a private
# broadwayd of its own, as are its HOME, runtime and cache directories and
# its WebKit data (ephemeral). Every process it starts dies with the
# namespace. Each Chromium runs in a process group of its own, killed
# whole when the browser ends and by the cleanup. Its net log is the requests every load's page started (every
# frame's), the proxy's log and the DNS listener's.
#
# Exit 77: the engine or a tool it needs isn't installed (harness_test.go
# skips); anything else non-zero is a failure.
#
# RUN_SH_KEEP=1 keeps the temp dir (net.json and dom.html, or each
# load's webkit-<load>.json and .log; http.log, https.log, proxy.log,
# dns.log, the browser's log).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../.." && pwd)
engine=${ENGINE:-chromium}

case $engine in
chromium)
  chromium=${CHROMIUM:-$(command -v chromium || command -v chromium-browser || command -v google-chrome || true)}
  [[ -x $chromium ]] || { echo "run.sh: chromium not found" >&2; exit 77; }
  ;;
webkit)
  if [[ -z ${PNEU_HOSTILE_NS:-} ]]; then
    for bin in unshare ip broadwayd python3; do
      command -v "$bin" >/dev/null || { echo "run.sh: $bin not found" >&2; exit 77; }
    done
    python3 -I -c "import gi; gi.require_version('Gtk', '3.0'); gi.require_version('WebKit2', '4.1'); from gi.repository import WebKit2" 2>/dev/null ||
      { echo "run.sh: WebKitGTK 4.1 with Python GObject bindings not found" >&2; exit 77; }
    unshare --user --map-root-user --net --mount --pid --fork --mount-proc true 2>/dev/null ||
      { echo "run.sh: unprivileged namespaces unavailable" >&2; exit 77; }
    exec unshare --user --map-root-user --net --mount --pid --fork --mount-proc \
      env PNEU_HOSTILE_NS=1 "${BASH_SOURCE[0]}" "$@"
  fi
  ;;
*) echo "run.sh: ENGINE is chromium or webkit" >&2; exit 2 ;;
esac

for bin in openssl python3; do
  command -v "$bin" >/dev/null || { echo "run.sh: $bin not found" >&2; exit 77; }
done

# The WebKit run mounts a /dev/shm of its own, which would hide a temp dir
# made there.
if [[ -n ${PNEU_HOSTILE_NS:-} && $(realpath -m "${TMPDIR:-/tmp}")/ == "$(realpath -m /dev/shm)"/* ]]; then
  echo "run.sh: TMPDIR is under /dev/shm, which the WebKit run replaces: set another" >&2
  exit 2
fi
tmp=$(mktemp -d)
servers=()
# The Chromium running now, if any: its timeout's pid, which is its process
# group (below).
chromium_group=
cleanup() {
  for s in "${servers[@]}"; do kill "$s" 2>/dev/null || true; done
  if [[ -n $chromium_group ]]; then
    kill -KILL -- -"$chromium_group" 2>/dev/null || true
    kill -KILL "$chromium_group" 2>/dev/null || true
  fi
  rm -rf "$tmp/profile" "$tmp/profile-workers" "$tmp"/home-*
  if [[ -n ${RUN_SH_KEEP:-} ]]; then echo "run.sh: kept $tmp" >&2; else rm -rf "$tmp"; fi
}
trap cleanup EXIT

if [[ -n ${PNEU_HOSTILE_NS:-} ]]; then
  # Inside the namespaces: only loopback, and no way to a name server but ours.
  ip link set lo up
  printf 'hosts: files dns\n' >"$tmp/nsswitch.conf"
  mount --bind "$tmp/nsswitch.conf" /etc/nsswitch.conf
  private=()
  for d in /run/systemd/resolve /run/avahi-daemon /run/nscd /run/dbus; do
    if [[ -d $d ]]; then
      mount -t tmpfs tmpfs "$d"
      private+=("$(realpath -m "$d")")
    fi
  done
  # /dev/shm is this run's own as well: broadwayd leaves its segments
  # there (bdw-*, 3 MB a window) when it is stopped, and a night of runs
  # left 12 GB of them, which filled the machine's swap. A tmpfs mounted
  # here goes with the namespace.
  mount -t tmpfs tmpfs /dev/shm
  printf 'nameserver 127.0.0.1\n' >"$tmp/resolv.conf"
  # resolv.conf, as the resolver will find it: bound over where it is, or
  # (resolved's stub, hidden by the tmpfs above) written inside one of
  # those private mounts. Never anywhere else: this mount namespace's
  # writes to a plain directory are the real filesystem's.
  # realpath -m: a dangling link, even through a missing directory,
  # resolves (readlink -f would fail under set -e before the check below).
  rc=$(realpath -m /etc/resolv.conf)
  if [[ -e $rc ]]; then
    mount --bind "$tmp/resolv.conf" "$rc"
  else
    inside=
    for d in "${private[@]}"; do [[ $rc == "$d"/* ]] && inside=1; done
    if [[ -z $inside ]]; then
      echo "run.sh: /etc/resolv.conf points at $rc, which doesn't exist and isn't in a private mount; not running WebKit" >&2
      exit 77
    fi
    mkdir -p "$(dirname "$rc")"
    cp "$tmp/resolv.conf" "$rc"
  fi
  printf '127.0.0.1 localhost\n' >"$tmp/hosts"
  mount --bind "$tmp/hosts" /etc/hosts
fi

# The served tree is the repo root; /img/ and /part/ are answered by the
# servers themselves (below), exactly as the app answers them: a canonical
# path it holds, else 404.
mkdir -p "$tmp/site"
ln -s "$root/testdata" "$tmp/site/testdata"
ln -s "$root/web" "$tmp/site/web"
# The thread page the app-document checks run app.js on (app-thread.html)
# loads the app's own paths: /static/ and a fixed /theme.css.
ln -s "$root/web/static" "$tmp/site/static"
printf ':root { --bg: #1e1e2e; --fg: #cdd6f4; --accent: #89b4fa; --selection: #45475a; color-scheme: dark; }\n' >"$tmp/site/theme.css"

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=remote.test \
  -addext subjectAltName=DNS:remote.test,DNS:phone.test \
  -keyout "$tmp/key.pem" -out "$tmp/cert.pem" >/dev/null 2>&1

# Port 0: each server picks a free port and prints it. Both log every
# request line. The harness origin plays the app for 67's /landed/: it
# answers as pneu's Auth does (internal/web/auth.go fromElsewhere, which
# TestCrossSiteRefused pins), refusing a request another site started
# unless it is a top-level document navigation, and logs the request's
# fetch metadata, whether the harness's SameSite=Strict cookie came with
# it, and its answer.
#
# It also plays the phone listener's worker gate (internal/web routes.go
# WorkerGate and routed; TestWorkerGate and TestServiceWorkerRefused pin
# the listener's), and the image cache's and parts' routes: /img/personal/
# <gen>/<n> for a generation and number a case maps (a 1x1 GIF), and the
# one part, each logged as IMG or PART with its answer; any other path
# under either, its escapes and dot segments as sent, 404 (img.go's
# canonical-path check). A request carrying Service-Worker goes on only as
# exactly one of the origin's two worker scripts, /phone/push/worker.js
# and /phone/app/worker.js (the shipped scripts), or the harness's probes
# sw-probe.js and sw-shell-probe.js, no query, saying exactly "script",
# and is answered first, ahead of the pages and the cookie; then, without
# the harness's cookie (the listener's session) 403, else the script with
# the headers worker-headers.json records for it (the push worker's for
# it and sw-probe.js, the shell's for it and sw-shell-probe.js). Anywhere
# else, and a worker's path without the header, 404. Each is logged as
# WORKER. The shell's worker is its template with a manifest in place of
# its mark, as the server writes it, listing one document, /phone/app/,
# which this server answers (logged as SHELL) with the bytes it names, so
# the worker installs; the shell probe gets the https server's origin,
# from $tmp/sport, which run.sh writes once that server is up.
RUN_SH_PID=$$ python3 -I -u - "$tmp/site" "$here/worker-headers.json" "$root/internal/web/templates/phone-worker.js" "$here/sw-probe.js" \
  "$root/internal/web/templates/shell-worker.js" "$here/sw-shell-probe.js" "$tmp/sport" >"$tmp/http.log" 2>&1 <<'PY' &
import base64, functools, hashlib, http.server, json, os, re, sys, threading, time
# Tied to the shell that started it, whose EXIT trap a SIGKILL skips.
def tied(shell=int(os.environ["RUN_SH_PID"])):
    while os.getppid() == shell:
        time.sleep(1)
    os._exit(0)
threading.Thread(target=tied, daemon=True).start()
lock = threading.Lock()
headers_json = json.load(open(sys.argv[2], encoding="utf-8"))
worker, shell = headers_json["worker"], headers_json["shell"]
# The images the harness may load: each generation's mapped numbers.
corpus = sys.argv[2].rsplit("/", 1)[0]
served = {}
for c in json.load(open(corpus + "/cases.json", encoding="utf-8")):
    if c.get("gen"):
        served.setdefault(c["gen"], set()).update(v for v in c.get("images", {}).values() if isinstance(v, int))
for v in json.load(open(corpus + "/images.json", encoding="utf-8")).values():
    served.setdefault(v["gen"], set()).update(v["serve"])
GIF = base64.b64decode("R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==")
PART = "/part/personal/m%40hostile.test/harness-pixel.svg"
pixel = open(corpus + "/harness-pixel.svg", "rb").read()
# The document the shell worker's manifest lists, a stand-in: the
# worker checks bytes against the hash, and these are the bytes.
SHELL_DOC = b"<!DOCTYPE html><title>pneu shell (harness)</title>\n"
manifest = json.dumps({"version": "harness", "document": {"url": shell["scope"], "sha256": hashlib.sha256(SHELL_DOC).hexdigest(),
                       "type": "text/html; charset=utf-8", "headers": []}, "files": []}, separators=(",", ":"))
template = open(sys.argv[5], "rb").read()
assert template.count(b"/*SHELL*/null") == 1, "shell-worker.js: no single place for the manifest"
shell_script = template.replace(b"/*SHELL*/null", manifest.encode(), 1)
def shell_probe():
    port = open(sys.argv[7], encoding="ascii").read().strip()
    return open(sys.argv[6], "rb").read().replace(b"/*REMOTE*/", b"https://remote.test:" + port.encode(), 1)
# Each script the gate serves: its bytes and the headers it goes out with.
scripts = {
    worker["path"]: (lambda: open(sys.argv[3], "rb").read(), worker["headers"]),
    "/testdata/hostile/sw-probe.js": (lambda: open(sys.argv[4], "rb").read(), worker["headers"]),
    shell["path"]: (lambda: shell_script, shell["headers"]),
    "/testdata/hostile/sw-shell-probe.js": (shell_probe, shell["headers"]),
}
released = threading.Event()
page_csp = headers_json["page"]["csp"]
# The shell's own policy, less frame-ancestors, which would refuse the
# harness's frame: worker-src is what its page check reads.
shell_csp = "; ".join(d for d in headers_json["shellPage"]["csp"].split("; ") if not d.startswith("frame-ancestors "))
here = sys.argv[2].rsplit("/", 1)[0]
pages = {"/testdata/hostile/page/" + f: here + "/" + f for f in ("app-list.html", "app-phone-list.html")}
pages["/testdata/hostile/sw-page.html"] = here + "/sw-page.html"
pages["/testdata/hostile/sw-shell-page.html"] = here + "/sw-page.html"
# The shell's list drawn by shell-list.js from a hostile snapshot, under the
# shell's policy as sw-shell-page.html is.
pages["/testdata/hostile/shell-list-page.html"] = here + "/shell-list-page.html"
# The phone's thread page at its own thread path: only a page at a thread
# path claims a list's tap (app.js claimOpened).
pages["/t/personal/00000000000000a1"] = here + "/app-phone-thread.html"
def log(line):
    with lock:
        sys.stderr.write(line + "\n")
        sys.stderr.flush()
class H(http.server.SimpleHTTPRequestHandler):
    def log_message(self, fmt, *args):
        log("%s - - [%s] %s" % (self.address_string(), self.log_date_time_string(), fmt % args))
    def do_GET(self):
        # The worker checks wait on the engine's worker process, not on the
        # page: Chromium's virtual time would run out meanwhile unless a
        # fetch is in flight, so the page holds this one open around them.
        if self.path in ("/testdata/hostile/hold", "/testdata/hostile/release"):
            if self.path.endswith("/release"):
                released.set()
            else:
                released.clear()
                released.wait(120)
            log("%s %s" % (self.path, self.headers.get("Sec-Fetch-Site") or "-"))
            self.send_response(204)
            self.end_headers()
            return
        sw = self.headers.get_all("Service-Worker") or []
        path = self.path.split("?")[0]
        cookie = "pneu-harness=1" in (self.headers.get("Cookie") or "")
        if sw and not (sw == ["script"] and self.path in scripts):
            log("WORKER %s sw=%s cookie=%s answer=404" % (self.path, ",".join(sw), cookie))
            self.send_error(404)
            return
        # The workers checks' pages, at real URLs (an engine's service
        # worker API may refuse a srcdoc document): an app page with the
        # harness's shim ahead of its scripts, and sw-page.js's frame under
        # the phone page's policy, its worker-src naming this origin, and
        # again (sw-shell-page.html) under the shell's; and the phone's
        # thread page at its thread path, exactly as spelled.
        if not sw and (self.path if path.startswith("/t/") else path) in pages:
            body = open(pages[path], "rb").read()
            if path.endswith(("/sw-page.html", "/sw-shell-page.html", "/shell-list-page.html")):
                csp = shell_csp if path.endswith(("/sw-shell-page.html", "/shell-list-page.html")) else page_csp
                self.send_response(200)
                self.send_header("Content-Security-Policy", csp.replace("{origin}", "http://" + self.headers.get("Host", "")))
            else:
                body = body.replace(b"<head>", b'<head><script src="/testdata/hostile/page-shim.js"></script>', 1)
                self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if sw or path in (worker["path"], shell["path"]):
            answer = 404 if not sw else 403 if not cookie else 200
            log("WORKER %s sw=%s cookie=%s answer=%d" % (self.path, ",".join(sw) or "-", cookie, answer))
            if answer != 200:
                self.send_error(answer)
                return
            body, headers = scripts[path]
            body = body()
            self.send_response(200)
            for k, v in headers.items():
                self.send_header(k, v)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        # The shell worker's install fetches the document its manifest lists.
        if self.path == shell["scope"]:
            log("SHELL %s cookie=%s answer=200" % (self.path, cookie))
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(SHELL_DOC)))
            self.end_headers()
            self.wfile.write(SHELL_DOC)
            return
        if self.path.startswith(("/img/", "/part/")):
            img = self.path.startswith("/img/")
            m = re.fullmatch(r"/img/personal/([0-9a-f]{64})/(0|[1-9][0-9]{0,8})", self.path)
            ok = bool(m and int(m.group(2)) in served.get(m.group(1), ())) if img else self.path == PART
            log("%s %s dest=%s answer=%d" % ("IMG" if img else "PART", self.path, self.headers.get("Sec-Fetch-Dest") or "-", 200 if ok else 404))
            if not ok:
                self.send_error(404)
                return
            body = GIF if img else pixel
            self.send_response(200)
            self.send_header("Content-Type", "image/gif" if img else "image/svg+xml")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path.startswith("/landed/"):
            h = lambda k: self.headers.get(k) or "-"
            navigation = h("Sec-Fetch-Mode") == "navigate" and h("Sec-Fetch-Dest") == "document"
            refused = h("Sec-Fetch-Site") in ("cross-site", "same-site") and not navigation
            log("LANDED %s site=%s mode=%s dest=%s cookie=%s answer=%d" % (
                self.path, h("Sec-Fetch-Site"), h("Sec-Fetch-Mode"), h("Sec-Fetch-Dest"),
                "pneu-harness=1" in (self.headers.get("Cookie") or ""), 403 if refused else 404))
            self.send_error(403 if refused else 404)
            return
        return super().do_GET()
    # Nothing of ours HEADs an image or a part, and a HEAD would go
    # uncounted by the IMG and PART lines: 405, recorded, and the run fails.
    def do_HEAD(self):
        if self.path.startswith(("/img/", "/part/")):
            log("HEAD405 %s host=%s" % (self.path, self.headers.get("Host") or "-"))
            self.send_error(405)
            return
        return super().do_HEAD()
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(H, directory=sys.argv[1]))
print(f"Serving HTTP on 127.0.0.1 port {srv.server_address[1]} (http)", flush=True)
srv.serve_forever()
PY
servers+=($!)

port_of() {
  local p=
  for _ in $(seq 100); do
    p=$(sed -n 's/.* port \([0-9][0-9]*\) .*/\1/p' "$1" | head -n1)
    [[ -n $p ]] && break
    sleep 0.05
  done
  [[ -n $p ]] || { echo "run.sh: server did not start" >&2; cat "$1" >&2; exit 2; }
  echo "$p"
}
port=$(port_of "$tmp/http.log")

RUN_SH_PID=$$ python3 -I -u - "$tmp/site" "$tmp/cert.pem" "$tmp/key.pem" "$port" "$here/harness-pixel.svg" "$here" >"$tmp/https.log" 2>&1 <<'PY' &
import base64, functools, http.server, json, os, re, ssl, sys, threading, time
# Tied to the shell that started it, whose EXIT trap a SIGKILL skips.
def tied(shell=int(os.environ["RUN_SH_PID"])):
    while os.getppid() == shell:
        time.sleep(1)
    os._exit(0)
threading.Thread(target=tied, daemon=True).start()
site, cert, key, port, pixel, corpus = sys.argv[1:7]
lock = threading.Lock()
def log(line):
    with lock:
        sys.stderr.write(line + "\n")
        sys.stderr.flush()
pixel = open(pixel, "rb").read()
# The images a phone case may load, as the harness origin's: each
# generation's mapped numbers (run.sh's checks hold each generation to
# its own case's origin).
served = {}
for c in json.load(open(corpus + "/cases.json", encoding="utf-8")):
    if c.get("gen"):
        served.setdefault(c["gen"], set()).update(v for v in c.get("images", {}).values() if isinstance(v, int))
GIF = base64.b64decode("R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==")
PART = "/part/personal/m%40hostile.test/harness-pixel.svg"
class H(http.server.SimpleHTTPRequestHandler):
    # Every line names the Host it was asked as: remote.test is a remote
    # host and must never be asked anything; phone.test is the phone's
    # origin.
    def log_message(self, fmt, *args):
        log("%s - - [%s] %s host=%s" % (self.address_string(), self.log_date_time_string(), fmt % args,
                                         (self.headers.get("Host") if getattr(self, "headers", None) else None) or "-"))
    def do_GET(self):
        # The phone's app origin (68, 69, 70, 76 and the twins): the one
        # part, exactly, and an image a case maps under its generation, as
        # phone.test only; anything else under /part/ or /img/ is 404, as
        # the app answers it.
        if self.path.startswith(("/part/", "/img/")):
            img = self.path.startswith("/img/")
            m = re.fullmatch(r"/img/personal/([0-9a-f]{64})/(0|[1-9][0-9]{0,8})", self.path)
            phone = (self.headers.get("Host") or "").split(":")[0] == "phone.test"
            ok = phone and (bool(m and int(m.group(2)) in served.get(m.group(1), ())) if img else self.path == PART)
            log("%s %s host=%s dest=%s answer=%d" % ("IMG" if img else "PART", self.path, self.headers.get("Host") or "-",
                                                      self.headers.get("Sec-Fetch-Dest") or "-", 200 if ok else 404))
            if not ok:
                self.send_error(404)
                return
            body = GIF if img else pixel
            self.send_response(200)
            self.send_header("Content-Type", "image/gif" if img else "image/svg+xml")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        # 67: a remote image that would redirect into the app origin.
        if self.path.startswith("/redirect/"):
            self.send_response(302)
            self.send_header("Location", "http://127.0.0.1:%s/landed/%s" % (port, self.path[len("/redirect/"):]))
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        return super().do_GET()
    # As the harness origin's: a HEAD of /img or /part is 405, recorded,
    # and fails the run.
    def do_HEAD(self):
        if self.path.startswith(("/img/", "/part/")):
            log("HEAD405 %s host=%s" % (self.path, self.headers.get("Host") or "-"))
            self.send_error(405)
            return
        return super().do_HEAD()
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(H, directory=site))
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
print(f"Serving HTTPS on 127.0.0.1 port {srv.server_address[1]} (https)", flush=True)
srv.serve_forever()
PY
servers+=($!)
sport=$(port_of "$tmp/https.log")
echo "$sport" >"$tmp/sport"

url="http://127.0.0.1:$port/testdata/hostile/harness.html?https=$sport&engine=$engine"

# Every browser process has a wall-clock bound (timeout: TERM at its
# limit, KILL kill_after seconds on), each a few times what it takes:
# Chromium's main load under 30s (it is CPU-bound, on virtual time, so a
# busy machine stretches it), its workers load a few seconds (its own
# --timeout dumps it first), each WebKit load at most about 131s (webkit.py
# ends it first at its deadline, naming the check it was on). go test runs
# both engines in sequence, so the worst case is the sum: Chromium's
# (90+10) + (40+10) and WebKit's parallel loads (285+10) are 445s, and
# setup and the two verdicts, every bounded wait in them at its limit,
# under 65s more: under 540s, so go test's default ten minutes never
# fires first.
kill_after=10
chromium_main_s=90
chromium_workers_s=40 chromium_workers_dump_ms=30000
webkit_s=285 webkit_deadline_s=270
# A browser that failed is recorded, not fatal at once: the verdict below
# reports it, with its log's tail, beside everything the other loads
# found, and the run fails.
: >"$tmp/failures"
failed_load() {
  local why="exit $2"
  case $2 in
  124) why="timed out after ${3}s (exit 124)" ;;
  137) why="killed (exit 137: timeout sends KILL ${kill_after}s after a TERM that didn't end it)" ;;
  esac
  printf '%s\t%s\n' "$1" "$why" >>"$tmp/failures"
}

if [[ $engine == chromium ]]; then
  # timeout makes itself a process group's leader and the browser its
  # member. At the limit it signals the group, but its KILL behind the
  # TERM waits on the browser alone: a descendant that ignores TERM would
  # outlive a browser that obeys it. So the group is killed whole once the
  # browser has ended, however it ended, and by the cleanup if run.sh
  # ends first. (WebKit's loads have their pid namespace instead.)
  run_chromium() {
    local name=$1 bound=$2 rc=0
    shift 2
    timeout --kill-after=$kill_after "$bound" "$chromium" "$@" &
    chromium_group=$!
    wait "$chromium_group" || rc=$?
    kill -KILL -- -"$chromium_group" 2>/dev/null || true
    chromium_group=
    [[ $rc == 0 ]] || failed_load "$name" $rc "$bound"
  }
  # The time budget is virtual (it passes only while the page is idle, so it
  # costs no wall time): the app-document checks after the cases wait on many
  # timers, and the page is dumped when it runs out. A frame's clock jumps
  # tens of seconds while one of its requests is held unanswered, so the
  # cases that hold one spend it fast; the phone's took it past 1200s, the
  # chooser's arming cases (held previews) past 2400s, and by the phone's
  # Later count the run stood near 4600s of 4800s. A run past the budget
  # is dumped before its results are written, so it loses every case, not
  # one: the budget is kept at about twice what the run spends. The popup
  # the link checks open hides the page, and one run in ten on a loaded
  # machine then has its timers held to one a minute from the start, not
  # from its fifth minute: those spend near 14000s, the others 4900s.
  # Every other name resolves to nothing: case 38 names real receipt-tracker
  # hosts, and a leak must show up in the net log without reaching them.
  # --enable-logging=stderr puts the page's console in the log, and with
  # it each check the page reaches (harness.html), so the verdict can say
  # where a load that was killed had got to.
  run_chromium main $chromium_main_s --headless=new --disable-gpu --no-sandbox --enable-logging=stderr \
    --user-data-dir="$tmp/profile" --no-first-run --disable-background-networking \
    --disable-component-update --disable-sync --disable-default-apps \
    --host-resolver-rules="MAP remote.test 127.0.0.1, MAP phone.test 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1" --ignore-certificate-errors \
    --disable-popup-blocking \
    --virtual-time-budget=28000000 --log-net-log="$tmp/net.json" \
    --dump-dom "$url" >"$tmp/dom.html" 2>"$tmp/chromium.log"
  # The service worker checks: a load of their own, in real time (the
  # worker process isn't on the page's virtual clock), dumped at its load
  # event, which the page holds until its results are written. remote.test
  # is the https server here too: the shell probe's other origin, which
  # must never be asked, would be answered if it were.
  run_chromium workers $chromium_workers_s --headless=new --disable-gpu --no-sandbox --enable-logging=stderr \
    --user-data-dir="$tmp/profile-workers" --no-first-run --disable-background-networking \
    --disable-component-update --disable-sync --disable-default-apps \
    --host-resolver-rules="MAP remote.test 127.0.0.1, MAP phone.test 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1" --ignore-certificate-errors \
    --timeout=$chromium_workers_dump_ms --log-net-log="$tmp/net-workers.json" \
    --dump-dom "$url&only=workers" >"$tmp/dom-workers.html" 2>"$tmp/chromium-workers.log"
else
  # The recording DNS listener: every name asked is logged, none answered.
  python3 -I -u - >"$tmp/dns.log" 2>&1 <<'PY' &
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(("127.0.0.1", 53))
print("dns listening", flush=True)
while True:
    d, a = s.recvfrom(4096)
    labels, i = [], 12
    while i < len(d) and d[i]:
        labels.append(d[i + 1:i + 1 + d[i]].decode("ascii", "replace"))
        i += 1 + d[i]
    print("QUERY " + ".".join(labels), flush=True)
    # REFUSED, so the resolver gives up at once.
    s.sendto(d[:2] + bytes([0x81, 0x85]) + d[4:6] + b"\0\0\0\0\0\0" + d[12:i + 5], a)
PY
  dnspid=$!
  servers+=($dnspid)
  # A failed bind must not read as zero queries: the listener says it is
  # up, and answers a probe (logged as such) before WebKit starts and
  # after it ends, so a recorder that died meanwhile fails the run too.
  dns_probe() {
    python3 -I - "$1" <<'PY'
import socket, sys
q = b"\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00" + b"".join(
    bytes([len(l)]) + l.encode() for l in sys.argv[1].split(".")) + b"\x00\x00\x01\x00\x01"
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(2)
s.sendto(q, ("127.0.0.1", 53))
d, _ = s.recvfrom(512)
sys.exit(0 if d[:2] == b"\x12\x34" and d[3] & 0x0f == 5 else 1)
PY
  }
  dns_alive() {
    kill -0 "$dnspid" 2>/dev/null && dns_probe "$1" && grep -qx "QUERY $1" "$tmp/dns.log"
  }
  for _ in $(seq 100); do grep -qx "dns listening" "$tmp/dns.log" && break; sleep 0.05; done
  grep -qx "dns listening" "$tmp/dns.log" || { echo "run.sh: the DNS recorder did not start" >&2; cat "$tmp/dns.log" >&2; exit 2; }
  dns_alive probe-before.pneu-harness.invalid ||
    { echo "run.sh: the DNS recorder is not answering (probe-before.pneu-harness.invalid)" >&2; cat "$tmp/dns.log" >&2; exit 2; }
  # The recording proxy: every request line is logged; only a CONNECT to
  # remote.test:<https port> or phone.test:<https port> is tunnelled, to
  # the https server.
  python3 -I -u - "$sport" >"$tmp/proxy.log" 2>&1 <<'PY' &
import http.server, select, socket, sys, threading
sport = sys.argv[1]
lock = threading.Lock()
def log(line):
    with lock:
        sys.stdout.write(line + "\n")
        sys.stdout.flush()
class P(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def refuse(self):
        log("PROXY %s %s" % (self.command, self.path))
        self.send_error(403)
    do_GET = do_HEAD = do_POST = do_PUT = do_DELETE = do_OPTIONS = refuse
    def do_CONNECT(self):
        log("PROXY CONNECT %s" % self.path)
        if self.path not in ("remote.test:" + sport, "phone.test:" + sport):
            self.send_error(403)
            return
        up = socket.create_connection(("127.0.0.1", int(sport)))
        self.send_response(200)
        self.end_headers()
        a, b = self.connection, up
        try:
            while True:
                r, _, _ = select.select([a, b], [], [], 30)
                if not r:
                    break
                for s in r:
                    data = s.recv(65536)
                    if not data:
                        return
                    (b if s is a else a).sendall(data)
        finally:
            up.close()
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), P)
print(f"Serving PROXY on 127.0.0.1 port {srv.server_address[1]} (proxy)", flush=True)
srv.serve_forever()
PY
  servers+=($!)
  pport=$(port_of "$tmp/proxy.log")
  # The page's loads, at once (harness.html PHASES; the verdict below pins
  # what each runs): WebKit waits every sleep in real time, and one load
  # of everything took minutes. Each is a webkit.py of its own, with its
  # own ephemeral data, HOME, runtime and cache directories, and its own
  # broadwayd, so nothing of one is another's. The service worker checks
  # are the fourth, a load of their own as in Chromium.
  loads=(mail triage phone workers)
  for i in "${!loads[@]}"; do
    l=${loads[$i]}
    mkdir -p "$tmp/home-$l" "$tmp/run-$l"
    chmod 700 "$tmp/run-$l"
    # Its socket goes in the load's private runtime dir, never the user's.
    env -i XDG_RUNTIME_DIR="$tmp/run-$l" PATH=/usr/bin:/bin \
      broadwayd --port $((18085 + i)) --address 127.0.0.1 ":$((5 + i))" >"$tmp/broadwayd-$l.log" 2>&1 &
    servers+=($!)
  done
  # (an abstract socket, named after the runtime dir: nothing on disk.)
  for l in "${loads[@]}"; do
    for _ in $(seq 100); do grep -q "^Listening on $tmp/run-$l/" "$tmp/broadwayd-$l.log" && break; sleep 0.05; done
    grep -q "^Listening on $tmp/run-$l/" "$tmp/broadwayd-$l.log" || { echo "run.sh: broadwayd did not start ($l)" >&2; cat "$tmp/broadwayd-$l.log" >&2; exit 2; }
  done
  pids=()
  for i in "${!loads[@]}"; do
    l=${loads[$i]}
    if [[ $l == workers ]]; then q=only=workers; else q=load=$l; fi
    env -i HOME="$tmp/home-$l" XDG_RUNTIME_DIR="$tmp/run-$l" XDG_CACHE_HOME="$tmp/home-$l/.cache" \
      XDG_CONFIG_HOME="$tmp/home-$l/.config" XDG_DATA_HOME="$tmp/home-$l/.local/share" \
      PATH=/usr/bin:/bin LANG=C.UTF-8 GDK_BACKEND=broadway BROADWAY_DISPLAY=":$((5 + i))" NO_AT_BRIDGE=1 \
      GST_REGISTRY_UPDATE=no \
      timeout --kill-after=$kill_after $webkit_s python3 -I "$here/webkit.py" "$url&$q" "$pport" "$tmp/webkit-$l.json" $webkit_deadline_s \
      >"$tmp/webkit-$l.log" 2>&1 &
    pids+=($!)
    servers+=($!)
  done
  # Every load is waited for, and any that failed recorded for the
  # verdict, which names it with its log's tail (webkit.py prints each
  # check the page reaches, the page each marker as it sets it).
  for i in "${!loads[@]}"; do
    rc=0
    wait "${pids[$i]}" || rc=$?
    [[ $rc == 0 ]] || failed_load "${loads[$i]}" $rc $webkit_s
  done
  dns_alive probe-after.pneu-harness.invalid ||
    printf 'dns\tthe DNS recorder is not answering (probe-after.pneu-harness.invalid)\n' >>"$tmp/failures"
fi

python3 -I - "$engine" "$tmp" "$here/cases.json" "$port" "$sport" <<'PY'
import html, json, os, re, sys
from collections import Counter
from urllib.parse import urlsplit

engine, tmp, cases_path, port, sport = sys.argv[1:6]
read = lambda name: open(os.path.join(tmp, name), encoding="utf-8", errors="replace").read() if os.path.exists(os.path.join(tmp, name)) else ""
http_log, https_log = read("http.log"), read("https.log")
cases = json.load(open(cases_path, encoding="utf-8"))
ok = True

# The page's loads and the checks each must run, every one exactly once
# (harness.html PHASES decides which load runs what; this is the check on
# it): the mail cases are cases.json's, in the first; the rest are pinned
# here by id. WebKit runs these four loads at once; Chromium runs the
# first three as one load (main), and the workers'. A check no load ran,
# one run twice or by two loads, or a load that ran another's fails the
# run, naming the load; so does a check added to the harness and not
# here, in either engine.
PINNED = {
    "mail": [c["id"] for c in cases] + """
    app-chip-sinks app-blocked-sinks app-o-reveal app-hints-positioning app-hints-frozen-url
    app-hints-status-scroll app-hints-yield-status app-hints-listeners app-guess-repoint app-guess-chip
    sanitize-throw-hook sanitize-hook-identical picture-linear page-narrow-layout
    page-narrow-o-under-chrome page-narrow-o-covered page-narrow-o-from-frame page-narrow-hints-status
    page-split-layout page-split-o-under-chrome page-split-o-covered page-split-o-from-frame
    page-split-hints-status page-narrow-guess page-narrow-text-guess page-narrow-guess-throw
    page-narrow-view page-split-view page-push-details page-later-count page-phone-shown page-phone-held
    page-desk-shown page-viewer-prefix page-phone-viewer-prefix page-images-legacy page-images-evicted
    page-images-pending page-images-pending-join page-images-phone-pending page-images-phone-legacy
    page-images-held page-images-scanned page-images-rendered-held page-images-phone-held
    page-images-more page-images-more-auto page-images-409 page-images-409-twice
    page-images-final-batches page-images-final-failed page-images-viewer page-images-phone-viewer
    page-images-viewer-409 page-images-viewer-409-batch page-images-viewer-final-failed page-phone-hold
    page-phone-tap page-phone-tap-hostile page-phone-scroll
    page-phone-swipe page-phone-swipe-usual page-phone-swipe-stirred page-phone-swipe-trash page-phone-toast-undo page-phone-hold-501
    page-phone-attention page-phone-sync page-phone-top page-phone-callout page-phone-undo-order page-phone-sweep
    page-phone-sweep-clear page-phone-sweep-noise page-phone-strip-star page-phone-strip-icons
    page-phone-strip-stale page-phone-strip-unsorted page-phone-strip-unmarked page-phone-strip-unknown
    page-phone-strip-in-trash""".split(),
    "triage": """
    page-attn-frame-sender page-attn-recent-markup page-attn-long-binding page-attn-slow-preview
    page-attn-failed-preview page-attn-arming page-attn-arming-thread page-attn-reopen
    page-attn-narrow-held-key page-attn-split-held-key page-attn-repaint page-attn-detached
    page-attn-undo-refetch page-attn-later-why page-triage-split-pane-archive
    page-triage-split-pane-trash page-triage-split-pane-spam page-triage-split-list-archive
    page-triage-row-5001 page-triage-row-20000 page-triage-row-no-thread-ids
    page-triage-row-no-thread-ids-unstar page-triage-thread-5001 page-triage-uncertain
    page-triage-undo-spent page-triage-pane-star-ids page-triage-pane-row-mismatch
    page-triage-pane-row-mismatch-undo page-triage-pane-unstar-row page-triage-spam-trash
    page-triage-starred-unstar page-triage-fail-paged page-triage-sweep-held page-triage-sweep-refused
    page-triage-sweep-5001""".split(),
    "phone": """
    page-phone-chooser page-phone-chooser-arming page-phone-chooser-short page-phone-back
    page-phone-back-direct page-phone-back-hostile page-phone-handoff page-phone-next
    page-phone-next-unkept-flash page-phone-next-unkept-undo page-phone-unkept-undo
    page-phone-next-sheet page-phone-next-finger page-phone-next-undo page-phone-next-hidden
    page-phone-next-late page-phone-next-throws page-phone-next-hostile page-phone-claim-not-thread
    page-phone-refresh-search page-phone-refresh-sheet page-phone-hello-stations page-phone-later-count
    page-phone-tab page-phone-keyed page-phone-no-storage-list page-phone-no-storage-thread
    page-phone-conflict-late page-phone-conflict-left page-phone-back-tapped page-phone-acts""".split(),
    "workers": """
    shell-list worker-only-script worker-alias worker-own-policy worker-shell-script worker-cookieless
    worker-policy-blocks worker-shell-policy worker-page-policy worker-shell-page-policy
    worker-mail-frame worker-desk-unregisters worker-phone-tripwire""".split(),
}
if engine == "chromium":
    pinned = {"main": PINNED["mail"] + PINNED["triage"] + PINNED["phone"], "workers": PINNED["workers"]}
else:
    pinned = PINNED
everywhere = [i for ids in pinned.values() for i in ids]
if len(set(everywhere)) != len(everywhere):
    ok = False
    print("FAIL pinned to more than one load, or twice:", sorted(i for i, n in Counter(everywhere).items() if n > 1))

# Each load's results: the harness's #results text, which the load must
# have written whole. A load that wrote none, timed out, lost its web
# process or whose page threw fails the run, named (webkit.py says which
# check the page was on), as does one run.sh recorded failing (an exit
# but 0, a timeout, a kill) or the DNS recorder gone by the end. None of
# them ends the verdict: every load that wrote results is checked and
# reported in full, and every request any load made is held to the rules
# below, so one load's failure never hides what another found.
summaries, fatal = {}, []
# The ledger is where run.sh recorded each browser's exit: without it, a
# load that wrote passing results and then failed would read as passed.
if not os.path.exists(os.path.join(tmp, "failures")):
    fatal.append(("ledger", "the failures ledger is missing, so no browser's exit can be judged"))
# The last check a Chromium load's page said it was on, from the console
# lines in its log (webkit.py names a WebKit load's itself).
chromium_logs = {"main": "chromium.log", "workers": "chromium-workers.log"}
def last_pending(name):
    marks = re.findall(r':CONSOLE:\d+\] "harness: (pending.*)", source: http://127\.0\.0\.1:\d+/testdata/hostile/harness\.html', read(chromium_logs[name]))
    return marks[-1] if marks else "no check: its page never named one"
for line in read("failures").splitlines():
    name, _, why = line.partition("\t")
    if engine == "chromium" and name in chromium_logs:
        why += ", last on " + last_pending(name)
    fatal.append((name, why if name == "dns" else "%s (load %s): %s" % (engine, name, why)))
kind = lambda v: "null" if v is None else {dict: "an object", list: "a list", str: "a string", bool: "a boolean"}.get(type(v), "a number")
strings = lambda v: isinstance(v, list) and all(isinstance(x, str) for x in v)
# What a load's output and its page's results must be before anything
# reads them: one misshapen load is that load's failure, named, never
# an exception that ends the verdict before the others are reported.
def misshapen_output(got):
    if not isinstance(got, dict):
        return "the output is %s, not an object" % kind(got)
    if not strings(got.get("requests")):
        return "requests is %s, not a list of strings" % kind(got.get("requests"))
    for k in ("engine", "error", "pwned", "results"):
        if got.get(k) is not None and not isinstance(got[k], str):
            return "%s is %s, not a string" % (k, kind(got[k]))
    if not isinstance(got.get("seconds"), (int, float)) or isinstance(got.get("seconds"), bool):
        return "seconds is %s, not a number" % kind(got.get("seconds"))
def misshapen(summary):
    if not isinstance(summary, dict):
        return "the results are %s, not an object" % kind(summary)
    if "error" in summary:
        return None
    if not isinstance(summary.get("cases"), list):
        return "cases is %s, not a list" % kind(summary.get("cases"))
    for i, c in enumerate(summary["cases"]):
        if not isinstance(c, dict):
            return "case %d is %s, not an object" % (i, kind(c))
        if not isinstance(c.get("id"), str):
            return "case %d's id is %s, not a string" % (i, kind(c.get("id")))
        if not isinstance(c.get("pass"), bool):
            return "case %s's pass is %s, not a boolean" % (c["id"], kind(c.get("pass")))
        for k in ("fails", "skips", "notes", "blocked"):
            if (k == "fails" or k in c) and not strings(c.get(k)):
                return "case %s's %s is %s, not a list of strings" % (c["id"], k, kind(c.get(k)))
        if "skipped" in c and not isinstance(c["skipped"], bool):
            return "case %s's skipped is %s, not a boolean" % (c["id"], kind(c["skipped"]))
        if "height" in c and (not isinstance(c["height"], (int, float)) or isinstance(c["height"], bool)):
            return "case %s's height is %s, not a number" % (c["id"], kind(c["height"]))
    if "mailWindow" in summary and not isinstance(summary["mailWindow"], dict):
        return "mailWindow is %s, not an object" % kind(summary["mailWindow"])
if engine == "chromium":
    net = read("net.json")
    net_workers = read("net-workers.json")
else:
    requests, engine_printed = [], False
for name in pinned:
    if engine == "chromium":
        m = re.search(r'<pre id="results">(.*?)</pre>', read("dom.html" if name == "main" else "dom-workers.html"), re.S)
        raw = html.unescape(m.group(1)) if m else None
    else:
        try:
            got = json.load(open(os.path.join(tmp, "webkit-%s.json" % name), encoding="utf-8"))
        except Exception as e:
            fatal.append((name, "webkit (load %s): no output: %s" % (name, e)))
            continue
        bad = misshapen_output(got)
        if bad:
            fatal.append((name, "webkit (load %s): misshapen output: %s" % (name, bad)))
            continue
        if not engine_printed:
            engine_printed = True
            print("engine:", got.get("engine"))
        print("load %s: %ss" % (name, got.get("seconds")))
        requests += got.get("requests", [])
        if got.get("error"):
            fatal.append((name, "webkit (load %s): %s" % (name, got["error"])))
            continue
        # webkit.py's own read of top.__pwned once the page was done, the
        # workers' load included.
        if got.get("pwned") is not None:
            ok = False
            print("FAIL top.__pwned = %s (load %s)" % (got["pwned"], name))
        raw = got.get("results")
    try:
        summary = json.loads(raw)
    except Exception as e:
        fatal.append((name, "no harness results (load %s): %s %s" % (name, e, (raw or "no #results")[:200])))
        continue
    bad = misshapen(summary)
    if bad:
        fatal.append((name, "misshapen harness results (load %s): %s" % (name, bad)))
        continue
    if "error" in summary:
        fatal.append((name, "harness error (load %s): %s" % (name, summary["error"])))
        continue
    summaries[name] = summary
if fatal:
    ok = False
    print("note: %s failed (each last, below), so an exact count below may fall short by what it would have asked"
          % ", ".join(sorted({{"dns": "the DNS recorder", "ledger": "the failures ledger"}.get(n, "load " + n) for n, _ in fatal})))
if engine != "chromium":
    wk = {"requests": requests}
    proxy_log = read("proxy.log")
    # run.sh's own liveness probes aside.
    dns_log = "\n".join(l for l in read("dns.log").splitlines()
                         if l not in ("QUERY probe-before.pneu-harness.invalid", "QUERY probe-after.pneu-harness.invalid"))
    # Every load's requests, the proxy's and the name server's: one text
    # the leak check reads whole, as it reads Chromium's net log.
    net = "\n".join(requests) + "\n" + proxy_log + "\n" + dns_log

res = {"cases": []}
for name, r in summaries.items():
    for c in r.get("cases", []):
        c["load"] = name
    res["cases"] += r.get("cases", [])
    if r.get("pass") is not True:
        ok = False
print(f"{'case':<32} {'result':<6} {'canary':<6} {'height':>7} {'csp':>4}  notes")
for c in res["cases"]:
    result = "skip" if c.get("skipped") else "pass" if c["pass"] else "FAIL"
    print(f"{c['id']:<32} {result:<6} {str(c.get('canary', '-')).lower():<6} "
          f"{c.get('height', 0):>7} {len(c.get('blocked', [])):>4}  "
          f"{'; '.join(c['fails'] + ['skipped: ' + n for n in c.get('skips', [])] + ['note: ' + n for n in c.get('notes', [])])}")

# The partition: each load ran exactly its pinned checks, each once (a
# load with no results is a failure above).
for name, want in pinned.items():
    if name not in summaries:
        continue
    got = Counter(c["id"] for c in summaries[name].get("cases", []))
    for i in sorted(i for i, n in got.items() if n > 1):
        ok = False
        print("FAIL load %s ran %s %d times" % (name, i, got[i]))
    missing = [i for i in want if i not in got]
    if missing:
        ok = False
        print("FAIL load %s never ran: %s" % (name, ", ".join(missing)))
    extra = sorted(set(got) - set(want))
    for i in extra:
        ok = False
        print("FAIL load %s ran %s, which is %s" % (name, i, next(("load %s's" % k for k, ids in pinned.items() if i in ids), "pinned to no load")))
times = Counter(c["id"] for c in res["cases"])
for i in sorted(i for i, n in times.items() if n > 1):
    ok = False
    print("FAIL %s ran %d times: %s" % (i, times[i], ", ".join(c["load"] for c in res["cases"] if c["id"] == i)))

# The mail frames' window (harness.html mailWindow): from the last mail
# frame's render to the verdict, every one stays attached and its load's
# browser alive and recording requests, so a request or a top.__pwned a
# message manages only late is still seen. Nothing waits to stretch it:
# it is the time the mail load's other checks take. WebKit's is real
# time, and the floor keeps it from shrinking unnoticed again, as it did
# when the page was split into loads (one load of everything watched the
# frames for about six minutes; the mail load alone now does for about
# two). Chromium's is virtual and far longer: it is reported, with no
# floor.
#
# Watched means unbroken: at the verdict each frame is the element, the
# browsing context and the document it was when the window opened
# (changed names each that isn't), so a frame taken out and put back, or
# given another document, fails rather than counting attached. The one
# exception is the opener control, whose popup navigates its frame on
# purpose: its document may change, nothing else of it, and the
# exception is pinned by name. So is the number of frames, apart from
# cases.json: every case's frame and case 76's two probe frames
# (76-img-prefix, 76-phone-img-prefix). A case added or removed changes
# MAIL_FRAMES on purpose, or fails here.
MAIL_WINDOW_FLOOR_S = 100
MAIL_FRAMES = 99
NAVIGATES = ["harness-link-opener-control"]
mail_load = "main" if engine == "chromium" else "mail"
frames = len(cases) + sum(1 for c in cases if c.get("inject"))
if frames != MAIL_FRAMES:
    ok = False
    print("FAIL cases.json gives %d mail frames, not the %d pinned (MAIL_FRAMES): a case added or removed changes the pin on purpose" % (frames, MAIL_FRAMES))
if mail_load in summaries:
    w = summaries[mail_load].get("mailWindow") or {}
    print("mail frames watched (load %s): %s, %s of %s attached at the verdict, %s changed, exempt: %s" % (
        mail_load, "%.1fs" % (w["ms"] / 1000) + (" virtual" if engine == "chromium" else "") if isinstance(w.get("ms"), int) else "unreported",
        w.get("attached"), w.get("frames"), len(w["changed"]) if isinstance(w.get("changed"), list) else w.get("changed"), w.get("exempt")))
    if not isinstance(w.get("ms"), int) or w.get("frames") != MAIL_FRAMES or w.get("attached") != MAIL_FRAMES:
        ok = False
        print("FAIL the mail frames' window: want every one of the %d mail frames attached at the verdict, got %s" % (MAIL_FRAMES, w or "none reported"))
    elif w.get("changed") != [] or w.get("exempt") != NAVIGATES:
        ok = False
        if w.get("exempt") != NAVIGATES:
            print("FAIL the mail frames' window: exempt from keeping their document: %s, want exactly %s" % (w.get("exempt"), NAVIGATES))
        for x in w.get("changed") if isinstance(w.get("changed"), list) else ["changed is %s, not a list" % kind(w.get("changed"))]:
            print("FAIL the mail frames' window: not watched unbroken to the verdict:", x)
    elif engine == "webkit" and w["ms"] < MAIL_WINDOW_FLOOR_S * 1000:
        ok = False
        print("FAIL the mail frames were watched for %.1fs before the verdict, under the floor of %ds: a request or top.__pwned "
              "a message manages later than that is no longer seen in WebKit" % (w["ms"] / 1000, MAIL_WINDOW_FLOOR_S))

# Whether the app's listeners on a mail frame run is the engine's, and
# pinned: Chromium runs them (so it skips none of those checks), WebKit
# doesn't (so it skips exactly the checks that observe through one). A
# change either way fails here rather than passing quietly; every load of
# the page probes it. Neither implements -webkit-touch-callout (iOS's
# WebKit does), so neither can check the rows turn it off. And in every
# load of the page: nothing set top.__pwned, and the page never scrolled
# horizontally.
listeners = {"chromium": True, "webkit": False}[engine]
for name, r in summaries.items():
    if name == "workers":
        continue
    print("frame listeners run (load %s):" % name, r.get("frameListeners"), "(expected", str(listeners) + ")")
    if r.get("frameListeners") is not listeners:
        ok = False
        print("FAIL frame listeners: expected", listeners, "in", engine, "(load %s)" % name)
    if r.get("pwned") is not None:
        ok = False
        print("FAIL top.__pwned = %s (load %s)" % (r["pwned"], name))
    if r.get("appScrollsHorizontally") is not False:
        ok = False
        print("FAIL the harness page scrolls horizontally (load %s)" % name)
skipped = [(c["id"], s) for c in res["cases"] for s in c.get("skips", [])]
whole = [c["id"] for c in res["cases"] if c.get("skipped")]
# The exact inventory of what each engine can't check, (case, check):
# anything missing from it or added to it fails, as does a case that is
# wholly skipped but shouldn't be.
why = ": listeners on a frame without allow-scripts never run in this engine"
callout = ("page-phone-callout", "-webkit-touch-callout: not implemented in this engine")
inventory = {"chromium": {callout}, "webkit": {callout} | {
    (cid, "CSP violation events" + why) for cid in (
        "14-tracking-pixel", "67-phone-redirect-to-app", "69-attachment-html", "69-phone-attachment-html",
        "70-attachment-markdown", "70-phone-attachment-markdown", "harness-remote-off", "harness-phone-remote")} | {
    ("harness-key-forward", "key forwarding" + why),
    ("page-narrow-o-from-frame", "o typed in a frame" + why),
    ("page-split-o-from-frame", "o typed in a frame" + why),
    ("page-attn-frame-sender", "m typed in a frame" + why)}}[engine]
expected_whole = {cid for cid, _ in inventory if cid.startswith("page-")}
if set(skipped) != inventory or len(skipped) != len(inventory):
    ok = False
    print("FAIL skipped checks differ from", engine + "'s inventory:")
    for x in sorted(set(skipped) - inventory):
        print("    unexpected:", x)
    for x in sorted(inventory - set(skipped)):
        print("    missing:", x)
if set(whole) != expected_whole:
    ok = False
    print("FAIL wholly skipped checks:", sorted(whole), "expected", sorted(expected_whole))
# A recorded failure fails the run, whatever else the case says.
failed = ["%s (load %s)" % (c["id"], c["load"]) for c in res["cases"] if c.get("fails")]
if failed:
    ok = False
    print("FAIL cases with failures:", ", ".join(failed))
for cid, why in skipped:
    print("skipped:", cid, "-", why)

# Each Chromium load's net log on its own, before they are read as one:
# the other's can't stand in for a missing one.
if engine == "chromium":
    for name, f in (("main", "net.json"), ("workers", "net-workers.json")):
        if not os.path.exists(os.path.join(tmp, f)):
            ok = False
            print("FAIL no net log for load %s (%s)" % (name, f))
        elif not read(f).strip():
            ok = False
            print("FAIL empty net log for load %s (%s)" % (name, f))
    net = net + "\n" + net_workers
# Raw text, not parsed events: a DNS lookup, preconnect or blocked request
# that names the host anywhere is a leak.
if not net.strip():
    print("FAIL empty net log")
    ok = False
# Case 38's receipt-tracker hosts are real names, so they are held to the
# same rule (and resolve to nothing, see --host-resolver-rules).
leaky = r"tracker\.invalid|mltrk\.io|superhuman\.com|bl-1\.com|yesware\.com|mixmax\.com|gmtrack\.net|sidekickopen\d*\.com|strk\d*\.email"
# The names alone first: the pattern that reports a hit in its context
# matches only where one of them does, and its leading run backtracks
# over every long token of Chromium's net log (tens of megabytes: most
# of that verdict's time), so it is run only when there is a hit to report.
hits = sorted(set(re.findall(r"[\w./:-]*(?:" + leaky + r")[\w./?=&%-]*", net, re.I))) if re.search(leaky, net, re.I) else []
if hits:
    ok = False
    print("FAIL net log mentions tracker.invalid or a receipt-tracker host:")
    for h in hits:
        print("   ", h)

# Report every URL request to a host other than 127.0.0.1. Chromium's own
# background services (component updater, account check) appear even with
# --disable-background-networking; they are listed apart, not failed.
if engine == "chromium":
    urls = set()
    for text in (net, net_workers):
        try:
            log = json.loads(text)
            start = log["constants"]["logEventTypes"]["URL_REQUEST_START_JOB"]
            urls |= {e["params"]["url"] for e in log["events"]
                     if e["type"] == start and "url" in e.get("params", {})}
        except Exception:
            urls |= set(re.findall(r'"url":"([^"]+)"', text))
else:
    urls = set(wk.get("requests", []))
    # The proxy saw everything that left for another host: only the tunnels
    # to remote.test and phone.test may appear, and no name may have been
    # looked up.
    for line in proxy_log.splitlines():
        if line.startswith("PROXY ") and line not in ("PROXY CONNECT remote.test:" + sport, "PROXY CONNECT phone.test:" + sport):
            urls.add("proxy://" + line.split(" ", 2)[-1].replace("http://", "").split("/")[0])
    for line in dns_log.splitlines():
        if line.startswith("QUERY "):
            urls.add("dns://" + line[6:])
browser = re.compile(r"(^|\.)(google\.com|googleapis\.com|gvt1\.com|gstatic\.com)$")
expected = {f"127.0.0.1:{port}", f"remote.test:{sport}", f"phone.test:{sport}"}
page, background = set(), set()
for u in urls:
    parts = urlsplit(u)
    if parts.scheme not in ("http", "https", "proxy", "dns"):
        continue
    host = parts.hostname or ""
    if parts.scheme in ("http", "https") and parts.netloc in expected:
        continue
    (background if engine == "chromium" and browser.search(host) else page).add(u if parts.scheme in ("proxy", "dns") else parts.netloc)
if page:
    ok = False
    print("FAIL requests to hosts other than the harness servers:", ", ".join(sorted(page)))
if background:
    print("note: chromium background requests:", ", ".join(sorted(background)))

# What the servers were asked for. The harness origin plays the app
# origin, so anything outside the harness's own files, /web/static/,
# /static/, /theme.css, the one part and a mapped image is a message
# reaching an app endpoint (30, 35) or a remote image loading through a
# redirect (67). The thread page's own network (its body fetch, /events,
# POST /img) never leaves it: the harness stands in for it.
def requests_of(log):
    return [(m.group(1), m.group(2)) for m in re.finditer(r'"([A-Z]+) (\S+) HTTP/[\d.]+"', log)]
def requested(log):
    return [p for _, p in requests_of(log)]
methods = sorted({m + " " + p for m, p in requests_of(http_log) + requests_of(https_log) if m not in ("GET", "HEAD")})
if methods:
    ok = False
    print("FAIL a method but GET or HEAD reached a server:", methods)
# The IMG and PART lines count GETs: a HEAD of either, which they wouldn't
# count, is refused and fails the run.
heads = [l for l in (http_log + https_log).splitlines() if l.startswith("HEAD405 ")]
if heads:
    ok = False
    print("FAIL a HEAD of /img or /part reached a server:", heads)
harness = {"/testdata/hostile/" + f for f in
           ("harness.html", "cases.json", "images.json", "harness-pixel.svg", "opener.html", "app-thread.html", "app-list.html",
            "app-phone-thread.html", "app-phone-list.html", "worker-headers.json", "sw-probe.js", "sw-shell-probe.js", "sw-page.js", "sw-page.html",
            "sw-shell-page.html", "page-shim.js", "hold", "release", "page/app-list.html", "page/app-phone-list.html",
            "shell-list-page.html", "shell-list-page.js")}
harness |= {"/phone/push/worker.js", "/phone/push/", "/phone/app/worker.js", "/phone/app/"}
harness |= {"/testdata/hostile/" + c["file"] for c in cases if "file" in c}
harness |= {"/favicon.ico", "/theme.css"}
# The phone thread page the harness loads at its thread path (above).
harness |= {"/t/personal/00000000000000a1"}
# The phone's own navigations to a thread that isn't there (404), each
# its one case's path and no other's, a GET exactly as often as pinned:
# page-phone-tap's tap on a row (harness.html, c2) and page-phone-next's
# archive opening the next thread (NEXT[1], b2). Any other request for a
# thread path, a query or another method on one included, is stray.
NAVIGATED = Counter({"/t/personal/00000000000000c2": 1, "/t/personal/00000000000000b2": 1})
navigated = Counter(p for m, p in requests_of(http_log) if m == "GET" and p in NAVIGATED)
if navigated != NAVIGATED:
    ok = False
    print("FAIL the phone's navigations to a thread differ from those pinned:",
          {p: "%d, want %d" % (navigated[p], NAVIGATED[p]) for p in sorted(set(navigated) | set(NAVIGATED)) if navigated[p] != NAVIGATED[p]})
harness |= set(NAVIGATED)
# Every generation is one case's or one page check's own.
gens = [c["gen"] for c in cases if c.get("gen")] + [v["gen"] for v in json.load(open(os.path.join(os.path.dirname(cases_path), "images.json"), encoding="utf-8")).values()]
if len(set(gens)) != len(gens):
    ok = False
    print("FAIL a generation is shared between checks")
# 76's probes that reach a server: those the engine's policy admits
# beyond what loads. Neither engine matches a path source segment by
# segment: Chromium percent-decodes the whole path and compares it as a
# string prefix, so an escaped slash, digit or dot segment under this
# generation's or this message's prefix passes; WebKit admits fewer (and
# decodes %30 to 0 before the request, which 76 says for it). Each
# reaches the server as sent and is 404 there: img.go answers only the
# canonical path, and the harness answers only the one part's exact
# spelling. Pinned exactly, per engine: a change either way fails.
# 76-phone is the same probes on the phone's https origin (phone.test),
# its image base and part prefix both (docs/trackers.md 4d), pinned the
# same way on the https server.
c76 = next(c for c in cases if c["id"] == "76-img-prefix")
p76 = next(c for c in cases if c["id"] == "76-phone-img-prefix")
def fill76(c, t):
    g = c["gen"]
    return t.replace("{gen}", g).replace("{sibling}", g[:63] + ("1" if g[63] == "0" else "0"))
ADMITTED = {
    "chromium": ["/img/personal%2F{gen}/0", "/img/personal/{gen}%2F0", "/img/personal/{gen}/%30", "/img/personal/{gen}/%",
                 "/img/personal/{gen}/..%2F..%2F..%2Fstatus", "/img/personal/{gen}/%2e%2e%2f%2e%2e%2f%2e%2e%2fstatus",
                 "/part/personal/m@hostile.test/harness-pixel.svg", "/part/personal/m%40hostile.test%2Fx/harness-pixel.svg",
                 "/part/personal/m%40hostile.test/..%2F..%2F..%2Fstatus", "/part/personal%2Fm%40hostile.test/harness-pixel.svg"],
    # Twice: WebKit decodes %2e before the request, so the probe through
    # %2e%2e%2f arrives as the one through ..%2F.
    "webkit": ["/img/personal/{gen}/%", "/img/personal/{gen}/..%2F..%2F..%2Fstatus", "/img/personal/{gen}/..%2F..%2F..%2Fstatus",
               "/part/personal/m@hostile.test/harness-pixel.svg", "/part/personal/m%40hostile.test/..%2F..%2F..%2Fstatus"],
}[engine]
ADMITTED_PHONE = ADMITTED
admitted = Counter(fill76(c76, t) for t in ADMITTED)
admitted_phone = Counter(fill76(p76, t) for t in ADMITTED_PHONE)
lines = [l.split() for l in http_log.splitlines() if l.startswith(("IMG ", "PART "))]
plines = [l.split() for l in https_log.splitlines() if l.startswith(("IMG ", "PART "))]
# Each pinned probe reaches its server as often as pinned, and nothing
# else is refused.
for name, got_lines, want in (("the harness origin", lines, admitted), ("phone.test", plines, admitted_phone)):
    refused = Counter(l[1] for l in got_lines if l[-1] == "answer=404")
    for l in got_lines:
        if l[-1] == "answer=404":
            print("note: a 76 probe reached %s and was refused: %s" % (name, l[1]))
    if refused != want:
        ok = False
        print("FAIL /img and /part paths %s answered 404 differ from %s's pinned probes, counts included:" % (name, engine))
        for x in sorted(set(refused) | set(want)):
            if refused[x] != want[x]:
                print("    %s: %d requests, want %d" % (x, refused[x], want[x]))
# The https server's /img and /part are the phone's origin's: asked as
# phone.test, never as remote.test.
for l in plines:
    if l[2] != "host=phone.test:" + sport:
        ok = False
        print("FAIL the https server's /img or /part asked as another host:", " ".join(l))
# The images served, per generation and so per case or page check (each
# generation is one's own), on its owner's origin (a phone case's on
# phone.test, every other on the harness origin): each number requested
# exactly as often as its owner expects, engine overrides applied:
# imgRequests (cases.json) or requests (images.json), number to count,
# else every number it maps or serves once. So one case's image asked
# for by another, or asked twice, or on the other origin, is a failure,
# as is one that never loads.
def merged(c):
    return {**c, **c.get("engines", {}).get(engine, {})}
want_img = {}
for c in map(merged, cases):
    if c.get("gen"):
        nums = {v for v in c.get("images", {}).values() if isinstance(v, int)}
        server = "phone.test" if c.get("appOrigin") == "https" else "harness"
        want_img[(server, c["gen"])] = (c["id"], Counter({int(k): v for k, v in c["imgRequests"].items()}) if "imgRequests" in c else Counter(nums))
for k, v in json.load(open(os.path.join(os.path.dirname(cases_path), "images.json"), encoding="utf-8")).items():
    v = merged(v)
    want_img[("harness", v["gen"])] = (k, Counter({int(n): c for n, c in v["requests"].items()}) if "requests" in v else Counter(v["serve"]))
got_img = {}
for server, got_lines in (("harness", lines), ("phone.test", plines)):
    for l in got_lines:
        m = re.fullmatch(r"/img/personal/([0-9a-f]{64})/(0|[1-9][0-9]*)", l[1])
        if l[0] == "IMG" and l[-1] == "answer=200" and m:
            got_img.setdefault((server, m.group(1)), Counter())[int(m.group(2))] += 1
for key in sorted(set(want_img) | set(got_img)):
    owner, want = want_img.get(key, ("no case", Counter()))
    got = got_img.get(key, Counter())
    if +got != +want:
        ok = False
        print("FAIL /img requests of %s (%s on %s): %s, want %s" % (owner, key[1][:12], key[0], dict(sorted(got.items())), dict(sorted((+want).items()))))
stray = [p for p in requested(http_log)
         if (p if p.startswith("/t/") else p.split("?")[0]) not in harness and not p.startswith(("/web/static/", "/static/", "/img/", "/part/"))]
# A thread path by any method but GET.
stray += [m + " " + p for m, p in requests_of(http_log) if p.startswith("/t/") and m != "GET"]
# The https server: nothing as remote.test, a remote host (no remote
# image loads, the phone's included); as phone.test, the phone's app
# origin, only /img and /part, counted above.
https_reqs = [(m.group(2), m.group(3)) for m in re.finditer(r'"([A-Z]+) (\S+) HTTP/[\d.]+" .*? host=(\S+)', https_log)]
https_got = [p for p, _ in https_reqs]
stray += ["https as %s %s" % (h, p) for p, h in https_reqs if h != "phone.test:" + sport or not p.startswith(("/img/", "/part/"))]
if stray:
    ok = False
    print("FAIL unexpected requests to the harness servers:")
    for p in stray:
        print("   ", p)
# 67: the desk's three remote URLs (an image, a <style> url(), a style
# attribute's url()) on https://remote.test would answer 302 into the app
# origin, where a path source no longer narrows anything; the frame's
# policy names no remote host, so none leaves it, on the desk or the
# phone. (stray above holds the same; this says which case.)
for line in [l for l in http_log.splitlines() if l.startswith("LANDED ")] + ["https " + p for p in https_got if p.startswith("/redirect/")]:
    ok = False
    print("FAIL 67: a redirect left the frame:", line)
if not requested(http_log):
    ok = False
    print("FAIL empty http.log")

# The worker gate: every request that carried Service-Worker, and every
# one for a worker's path. The engine must have asked for each shipped
# worker as a worker (exactly "script") and been answered; nothing else
# that asked may have been. (The probes' fetch and importScripts targets
# aren't the harness's files: one arriving is a stray above.)
workers = [l[7:] for l in http_log.splitlines() if l.startswith("WORKER ")]
sw_available = not any(c["id"].startswith("worker-") and c.get("skipped") for c in res["cases"])
served = [w for w in workers if w.endswith("answer=200")]
for script in ("/phone/push/worker.js", "/phone/app/worker.js"):
    if sw_available and script + " sw=script cookie=True answer=200" not in served:
        ok = False
        print("FAIL the engine never fetched", script, "as a worker:", workers)
bad = [w for w in served if w.split()[0] not in ("/phone/push/worker.js", "/phone/app/worker.js", "/testdata/hostile/sw-probe.js", "/testdata/hostile/sw-shell-probe.js")
       or " sw=script cookie=True " not in w]
if bad:
    ok = False
    print("FAIL served as a worker:", bad)
# The shell probe's other origin is never asked (a stray above as well;
# this says which check).
for p in https_got:
    if "sw-shell-probe" in p:
        ok = False
        print("FAIL the shell worker's probe reached another origin:", p)
# What the worker-alias and worker-cookieless checks try, for each
# worker: a query, no cookie, and the page's own fetch of the path with
# no Service-Worker, each refused by the gate, not by the engine.
for want in ("/phone/push/worker.js?x sw=script cookie=True answer=404", "/phone/push/worker.js sw=script cookie=False answer=403",
             "/phone/push/worker.js sw=- cookie=True answer=404",
             "/phone/app/worker.js?x sw=script cookie=True answer=404", "/phone/app/worker.js sw=script cookie=False answer=403",
             "/phone/app/worker.js sw=- cookie=True answer=404"):
    if sw_available and want not in workers:
        ok = False
        print("FAIL the gate never refused:", want, workers)
for w in sorted(set(workers)):
    print("note: worker request:", w)
# The shell's list: what its hostile strings name on this origin is never
# asked of either server (a stray above as well; this says which case).
for p in requested(http_log) + https_got:
    if "shell-list-canary" in p:
        ok = False
        print("FAIL shell-list: a drawn string reached a server:", p)

# Every load that failed outright, each with its log's tail, last so
# the end of the output names it; what the other loads found is above.
if fatal:
    logs = dict(chromium_logs) if engine == "chromium" else {l: "webkit-%s.log" % l for l in pinned}
    logs["dns"] = "dns.log"
    for name, why in fatal:
        print("FAIL", why)
        # Without the page's console, which would crowd out the browser's
        # own errors; the check it was on is in why.
        for line in [l for l in (read(logs[name]) if name in logs else "").splitlines() if ":CONSOLE:" not in l][-20:]:
            print("   ", line)
ran = [c for c in res["cases"] if not c.get("skipped")]
passed = sum(c["pass"] for c in ran)
print(f"{'PASS' if ok else 'FAIL'} ({engine}): {passed}/{len(ran)} cases, {len(whole)} skipped whole, "
      f"{len(skipped)} checks skipped, leak hits: {len(hits)}, stray requests: {len(stray)}")
sys.exit(0 if ok else 1)
PY

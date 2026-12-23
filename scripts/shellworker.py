"""Drive WebKitGTK for TestShellWorkerBrowser (internal/web,
docs/phone-local.md "As built: 1b"): the test decides every step and
every check; this only does what each line on stdin says and answers one
line on stdout. The same protocol as scripts/shellworker.mjs.

    python3 -I shellworker.py <origin> <cookie> <data-dir>

The test runs this inside namespaces of its own (user, network, mount,
pid) whose only network is their loopback, on a private broadwayd, as
testdata/hostile/run.sh runs WebKit. origin is the test's phone listener
(https://127.0.0.1:<port>), whose certificate errors are ignored; every
other host goes to a proxy that isn't there. The website data is
persistent, as a Home Screen app's is, and kept under data-dir, a
directory the test makes in its own temporary HOME and removes with it.

Every new document records, before its scripts run, each service worker
call any script makes in window.__swCalls, and the shell's page every
state of its list in window.__shellLog (scripts/swcalls.js).

A request is {id, op, ...}: standalone {on} (navigator.standalone true in
every new document, before its scripts, or not), navigate {url} (answers
at the main frame's next finished load), eval {js} (an expression,
awaited), loads (finished main-frame loads since the last navigate
began), screen {width, height, left, right} (the window's size; safe-area
insets this engine can't set, and a screen with any it answers as
unsupported, the size still set), touch {phase: start | move | end, x, y}
(one finger, as the .mjs has it), quit. fromWorker is Chromium's alone:
this engine answers it as unsupported, and the test records that part as
skipped.
"""

import ctypes
import json
import os
import sys
import time

import gi

gi.require_version("Gdk", "3.0")
gi.require_version("Gtk", "3.0")
gi.require_version("WebKit2", "4.1")
gi.require_version("Soup", "3.0")
from gi.repository import Gdk, GLib, Gtk, Soup, WebKit2  # noqa: E402

origin, cookie, data_dir = sys.argv[1], sys.argv[2], sys.argv[3]

# A broadway display with no client has no resolution (webkit.py).
Gtk.Settings.get_default().set_property("gtk-xft-dpi", 96 * 1024)

data = WebKit2.WebsiteDataManager(
    base_data_directory=os.path.join(data_dir, "data"),
    base_cache_directory=os.path.join(data_dir, "cache"),
)
data.set_tls_errors_policy(WebKit2.TLSErrorsPolicy.IGNORE)
data.set_network_proxy_settings(
    WebKit2.NetworkProxyMode.CUSTOM,
    WebKit2.NetworkProxySettings.new("http://127.0.0.1:9", ["127.0.0.1"]),
)
context = WebKit2.WebContext.new_with_website_data_manager(data)

settings = WebKit2.Settings()
settings.set_enable_javascript(True)
settings.set_enable_dns_prefetching(False)
settings.set_enable_hyperlink_auditing(False)
settings.set_enable_page_cache(False)
settings.set_hardware_acceleration_policy(WebKit2.HardwareAccelerationPolicy.NEVER)

content = WebKit2.UserContentManager()
view = WebKit2.WebView(web_context=context, settings=settings, user_content_manager=content)
window = Gtk.OffscreenWindow()
window.set_default_size(390, 844)
window.add(view)
window.show_all()

STANDALONE = "Object.defineProperty(Navigator.prototype, 'standalone', { get() { return true; }, configurable: true });"
with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "swcalls.js"), encoding="utf-8") as f:
    SWCALLS = f.read()
# WebKitGTK (2.54, no GPU) ends its web process when a page opted into
# cross-document view transitions goes to another of its origin, so every
# page here opts out again: no slide is shown, or checked, in this engine
# (testdata/hostile/harness.html noTransitions). It is a constructed sheet,
# which the shell's style-src doesn't cover and which comes after the page's
# own whenever they load, and it is there from the start: / as the app goes
# on to the shell from its head.
CUTS = """{
  const s = new CSSStyleSheet();
  s.replaceSync('@view-transition { navigation: none; }');
  document.adoptedStyleSheets = [s];
}"""


def user_script(src):
    return WebKit2.UserScript.new(src, WebKit2.UserContentInjectedFrames.TOP_FRAME, WebKit2.UserScriptInjectionTime.START, None, None)


content.add_script(user_script(SWCALLS))
content.add_script(user_script(CUTS))
state = {"loads": 0, "nav": None, "failed": None, "timer": 0, "next": None}
evals = set()  # asked, and not answered


def out(m):
    sys.stdout.write(json.dumps(m) + "\n")
    sys.stdout.flush()


def answer(rid, value=None, error=None):
    if error is None:
        out({"id": rid, "ok": True, "value": value})
    else:
        out({"id": rid, "ok": False, "error": error})


def load_changed(v, event):
    if event == WebKit2.LoadEvent.COMMITTED:
        # What was asked of the document before has no answer now; the
        # engine says so only when it next collects garbage.
        for rid in list(evals):
            evals.discard(rid)
            answer(rid, error="eval: the document went away")
    if event != WebKit2.LoadEvent.FINISHED:
        return
    if state["next"]:
        GLib.idle_add(begin, state["next"])
        state["next"] = None
        return
    state["loads"] += 1
    rid = state["nav"]
    if rid is not None:
        state["nav"] = None
        GLib.source_remove(state["timer"])
        answer(rid, {"errorText": state["failed"]} if state["failed"] else {})


def load_failed(v, event, uri, error):
    state["failed"] = error.message
    # Handled: the engine's own error page would be a load of its own, to
    # finish as the next navigate's or be cancelled by it.
    return True


def begin(url):
    state["loads"], state["failed"] = 0, None
    view.load_uri(url)
    return False


view.connect("load-changed", load_changed)
view.connect("load-failed", load_failed)
# A finger held opens the engine's menu, which would take every touch after.
view.connect("context-menu", lambda *_: True)
view.connect("web-process-terminated", lambda v, why: (out({"ok": False, "error": "web process ended: %s" % why}), Gtk.main_quit()))


def nav_timeout(rid):
    if state["nav"] == rid:
        state["nav"] = None
        answer(rid, error="no load within 60s")
    return False


def evaluated(v, res, rid):
    if rid not in evals:
        return
    evals.discard(rid)
    try:
        got = v.call_async_javascript_function_finish(res)
    except GLib.Error as e:
        answer(rid, error="eval: " + e.message)
        return
    if got is None or got.is_undefined() or got.is_null():
        answer(rid, None)
        return
    try:
        answer(rid, json.loads(got.to_json(0)))
    except Exception as e:  # a value JSON can't carry
        answer(rid, error="eval: " + str(e))


# touch gives the view a finger as GTK gives it one from a touch screen:
# the engine makes the touch and pointer events of it, and the scroll. A
# touch's sequence can't be set from Python, and WebKit takes none for no
# finger, so it is written where GdkEventTouch keeps it.
SEQUENCE = 56
PHASES = {"start": Gdk.EventType.TOUCH_BEGIN, "move": Gdk.EventType.TOUCH_UPDATE, "end": Gdk.EventType.TOUCH_END}
finger = {"x": 195, "y": 24}


def touch(req):
    finger.update({k: req[k] for k in ("x", "y") if k in req})
    e = Gdk.Event.new(PHASES[req["phase"]])
    e.touch.window = view.get_window()
    e.touch.send_event = 1
    e.touch.time = int(time.monotonic() * 1000) & 0xFFFFFFFF
    e.touch.x = e.touch.x_root = finger["x"]
    e.touch.y = e.touch.y_root = finger["y"]
    e.set_device(Gdk.Display.get_default().get_default_seat().get_pointer())
    ctypes.c_void_p.from_address(hash(e) + SEQUENCE).value = 1
    if hash(e.get_event_sequence()) != 1:
        raise RuntimeError("GdkEventTouch isn't laid out as expected")
    Gtk.main_do_event(e)
    if req["phase"] == "end":
        finger.update(x=195, y=24)


def handle(req):
    rid, op = req.get("id"), req.get("op")
    if op == "standalone":
        content.remove_all_scripts()
        content.add_script(user_script(SWCALLS))
        content.add_script(user_script(CUTS))
        if req.get("on"):
            content.add_script(user_script(STANDALONE))
        answer(rid)
    elif op == "navigate":
        state["nav"] = rid
        state["timer"] = GLib.timeout_add_seconds(60, nav_timeout, rid)
        # A load the page itself began and hasn't finished is ended first,
        # or its end would be taken for this one's.
        if view.is_loading():
            state["next"] = req["url"]
            view.stop_loading()
        else:
            begin(req["url"])
    elif op == "eval":
        evals.add(rid)
        view.call_async_javascript_function("return (" + req["js"] + ");", -1, None, None, None, None, evaluated, rid)
    elif op == "loads":
        answer(rid, state["loads"])
    elif op == "quit":
        answer(rid)
        Gtk.main_quit()
    elif op == "touch":
        try:
            touch(req)
            answer(rid)
        except Exception as e:  # the test records the part as skipped
            answer(rid, error="touch: " + str(e))
    elif op == "screen":
        # An offscreen window is its default size or its child's request,
        # whichever is larger, and takes no resize.
        window.set_default_size(req["width"], req["height"])
        view.set_size_request(req["width"], req["height"])
        window.queue_resize()
        if req.get("top") or req.get("left") or req.get("right"):
            answer(rid, error="safe-area insets unsupported in WebKitGTK")
        else:
            answer(rid)
    elif op == "fromWorker":
        answer(rid, error="unsupported in WebKitGTK")
    else:
        answer(rid, error="no op %s" % op)


buf = b""


def readable(fd, cond):
    global buf
    chunk = os.read(fd, 65536)
    if not chunk:
        Gtk.main_quit()
        return False
    buf += chunk
    while b"\n" in buf:
        line, buf = buf.split(b"\n", 1)
        if line.strip():
            handle(json.loads(line))
    return True


def cookie_set(cm, res):
    try:
        cm.add_cookie_finish(res)
    except GLib.Error as e:
        out({"ok": False, "error": "cookie: " + e.message})
        Gtk.main_quit()
        return
    GLib.io_add_watch(sys.stdin.fileno(), GLib.PRIORITY_DEFAULT, GLib.IO_IN | GLib.IO_HUP, readable)
    out({"ready": True})


c = Soup.Cookie.new("__Host-pneu-phone", cookie, "127.0.0.1", "/", -1)
c.set_secure(True)
c.set_http_only(True)
c.set_same_site_policy(Soup.SameSitePolicy.STRICT)
data.get_cookie_manager().add_cookie(c, None, cookie_set)
Gtk.main()

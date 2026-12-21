"""Loads the hostile harness in WebKitGTK and writes what it found.

run.sh runs this under ENGINE=webkit, inside a network namespace of its
own and on a private broadwayd display, so nothing reaches the network or
the desktop. Usage:

    python3 -I webkit.py <harness URL> <proxy port> <out.json> <deadline s>

Every request the page starts is recorded (resource-load-started, every
frame's), and every host but 127.0.0.1 goes to run.sh's recording proxy:
the stand-in for Chromium's --host-resolver-rules and its net log. A link
the harness clicks opens its window in a related view, as Chromium's
--disable-popup-blocking lets it. The results are the harness's own
#results text once it sets body[data-done]. Until then that text says
which check the page is on ("pending: <id>"): a deadline, or a web
process that ends, is reported with it, and each change is printed, so
the log's tail names it even if this process is killed. The page also
posts each marker here as it sets it (the "pending" message handler),
which leaves the web process at once: a hang that never yields to the
poll still names its check.
"""

import json
import sys
import time

import gi

gi.require_version("Gtk", "3.0")
gi.require_version("WebKit2", "4.1")
from gi.repository import GLib, Gtk, WebKit2  # noqa: E402

# deadline_s: real seconds (WebKit has no virtual clock, so the harness's
# waits are waited). run.sh sets it, a little under its own timeout, so a
# hang ends here and names the check it was on.
url, proxy_port, out_path, deadline_s = sys.argv[1], int(sys.argv[2]), sys.argv[3], int(sys.argv[4])

# A broadway display with no client has no resolution: WebKit would scale
# by it (a device pixel ratio of -1/96). 96 dpi is 1:1.
Gtk.Settings.get_default().set_property("gtk-xft-dpi", 96 * 1024)

data = WebKit2.WebsiteDataManager.new_ephemeral()
data.set_tls_errors_policy(WebKit2.TLSErrorsPolicy.IGNORE)
data.set_network_proxy_settings(
    WebKit2.NetworkProxyMode.CUSTOM,
    WebKit2.NetworkProxySettings.new("http://127.0.0.1:%d" % proxy_port, ["127.0.0.1"]),
)
context = WebKit2.WebContext.new_with_website_data_manager(data)
# Console output is off in an ephemeral session, so the page's markers
# come by message instead.
content = WebKit2.UserContentManager()
content.register_script_message_handler("pending")
context.set_cache_model(WebKit2.CacheModel.DOCUMENT_VIEWER)

settings = WebKit2.Settings()
settings.set_enable_javascript(True)
settings.set_javascript_can_open_windows_automatically(True)
settings.set_enable_dns_prefetching(False)
settings.set_enable_hyperlink_auditing(False)
settings.set_enable_developer_extras(False)
settings.set_enable_page_cache(False)
settings.set_hardware_acceleration_policy(WebKit2.HardwareAccelerationPolicy.NEVER)
settings.set_enable_write_console_messages_to_stdout(True)

requests = []
windows = []
result = {"engine": "WebKitGTK %d.%d.%d" % (WebKit2.get_major_version(), WebKit2.get_minor_version(), WebKit2.get_micro_version())}


def watch(view):
    view.connect("resource-load-started", lambda v, res, req: requests.append(req.get_uri()))
    view.connect("create", create)
    view.connect("web-process-terminated", lambda v, why: finish("web process ended: %s, on %s" % (why, pending)))


def show(view, width, height):
    w = Gtk.OffscreenWindow()
    w.set_default_size(width, height)
    w.add(view)
    w.show_all()
    windows.append(w)


def create(view, action):
    # A link the harness clicked (opener.html reports and closes itself).
    popup = WebKit2.WebView(related_view=view, settings=settings)
    watch(popup)
    popup.connect("ready-to-show", lambda p: show(p, 640, 480))
    popup.connect("close", lambda p: p.get_parent() and p.get_parent().destroy())
    return popup


done = False
# The page's #results text while it isn't done: "pending: <id>".
pending = "the page's first poll"


def finish(error=None):
    global done
    if done:
        return
    done = True
    if error:
        result["error"] = error
    result["requests"] = requests
    result["seconds"] = round(time.monotonic() - started, 1)
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(result, f)
    Gtk.main_quit()


view = WebKit2.WebView(web_context=context, settings=settings, user_content_manager=content)
watch(view)
show(view, 1024, 768)


def poll():
    if done:
        return False
    view.evaluate_javascript(
        "JSON.stringify({done: document.body && document.body.dataset.done === '1',"
        " results: document.getElementById('results') && document.getElementById('results').textContent,"
        " pwned: top.__pwned === undefined ? null : String(top.__pwned)})",
        -1, None, None, None, polled)
    return True


def marked(manager, res):
    global pending
    got = res.get_js_value().to_string() if hasattr(res, "get_js_value") else res.to_string()
    if not done and got != pending:
        pending = got[:200]
        print("harness: " + pending, flush=True)


content.connect("script-message-received::pending", marked)


def polled(v, res):
    global pending
    try:
        got = json.loads(v.evaluate_javascript_finish(res).to_string())
    except GLib.Error:
        return
    if got.get("done"):
        result["results"] = got["results"]
        result["pwned"] = got["pwned"]
        finish()
    elif got.get("results") and got["results"] != pending and len(got["results"]) < 200:
        pending = got["results"]
        print("harness: " + pending, flush=True)


started = time.monotonic()
GLib.timeout_add(500, poll)
GLib.timeout_add_seconds(deadline_s, lambda: finish("timed out after %ds, on %s" % (deadline_s, pending)))
view.load_uri(url)
Gtk.main()

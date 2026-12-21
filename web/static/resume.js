// resume.js — the phone's event stream (docs/phone.md, "The page on a
// phone", P8). iOS suspends a backgrounded Home Screen app and its stream
// dies without a word. So on a pageshow from the back-forward cache, and
// on becoming visible after being hidden, the page closes the stream it
// holds, opens one, and acts on nothing until that stream's hello: hello
// reconciles the page (the list and the thread against the generation it
// names), and only then is a sync asked for. A load goes the same way: a
// Home Screen app opened cold has no `pneu open` to ask for its sync, so
// the page asks, after its first hello (app.js spaces these out across
// the app's pages). One stream at a time, and never a refresh racing a
// reconnect. No DOM and no EventSource here: app.js hands in what opens
// and closes a stream, and web/resume.test.js runs this under node
// --test. Only the phone's page loads it (base.html); the desk keeps its
// own return (app.js returnedToWindow).
(function (root) {
  'use strict';

  // create wires a page's stream to its returns. io:
  //   open(onHello)  opens a stream and returns it; onHello(data) for each
  //                  hello it carries (a stream reconnecting by itself
  //                  opens with another)
  //   close(stream)  closes one
  //   hello(data)    reconciles the page from a hello
  //   back()         asks for the sync a load or a return owes, after the
  //                  first hello of the stream it opened
  //
  // startHidden is document.hidden at load: a page loaded in the
  // background opens nothing until it is first shown, and that showing is
  // its start.
  function create(io, startHidden) {
    var stream = null;
    var seq = 0;         // which stream is current: a closed one's hello is dropped
    var hides = 0;       // how many times the page has gone hidden
    var openedAt = -1;   // hides when the current stream opened
    var hidden = !!startHidden;
    var owed = false;    // a sync, waiting on the current stream's hello
    var heard = 0;       // the last stream (seq) to say hello

    function connect() {
      if (stream) io.close(stream);
      var my = ++seq;
      openedAt = hides;
      owed = true;
      stream = io.open(function (data) {
        if (my !== seq) return;
        heard = my;
        io.hello(data);
        if (owed) {
          owed = false;
          io.back();
        }
      });
    }

    function hide() {
      if (hidden) return;
      hidden = true;
      hides++;
    }

    // returned: the page is back. A stream opened since it last went
    // hidden is already this return's (pageshow and visibilitychange both
    // fire for one return, in either order): it is kept.
    function returned() {
      hidden = false;
      if (stream && openedAt === hides) return;
      connect();
    }

    return {
      // start opens the page's first stream, or leaves it for the page's
      // first showing if it loaded hidden.
      start: function () {
        if (!hidden && !stream) connect();
      },
      pagehide: hide,
      pageshow: function (persisted) {
        if (persisted) returned();
      },
      visibility: function (isHidden) {
        if (isHidden) hide();
        else if (hidden) returned();
      },
      // settled says the page is showing and its current stream has said
      // hello. A refresh timer armed before the page went hidden waits on
      // it: the new stream's hello decides what is stale, and re-arms one
      // if anything still is.
      settled: function () { return !hidden && stream !== null && heard === seq; },
      // current is the stream held now (tests).
      current: function () { return stream; },
    };
  }

  // syncer is the phone's sync on a load or a return, at most one per gap
  // across the app's pages. io:
  //   last()        when the server last queued one (0: never), from
  //                 storage every page shares
  //   ack(t)        records one it queued
  //   post()        asks for it: a promise of {queued, wait}, whether the
  //                 server queued any account, and if not, in how many
  //                 seconds it may (its own spacing, PhoneSyncGap)
  //   later(f, ms)  runs f after ms (setTimeout)
  //   now()         the clock
  // A sync counts only once the server has queued it: a page that
  // navigates away before the answer, or one the server held off, leaves
  // it owed. Held off, the page asks again when the server says it may.
  // One request at a time per page, one owed ask at a time.
  function syncer(io, gap) {
    var busy = false;
    var owed = null;
    function ask() {
      var t = io.now();
      var last = io.last();
      if (busy || (last <= t && t - last < gap)) return false;
      busy = true;
      io.post().then(function (r) {
        busy = false;
        if (r && r.queued) {
          io.ack(io.now());
        } else if (r && r.wait > 0 && !owed) {
          owed = io.later(function () { owed = null; ask(); }, r.wait * 1000);
        }
      }, function () {
        busy = false;
      });
      return true;
    }
    return ask;
  }

  // oldIcon reports whether a load is an old Home Screen icon's launch:
  // an icon added before the shell, whose start page is / (docs/phone.md,
  // "As built: pairing by QR"). The server marks the page (data-launch on
  // the root) only for a GET of / that the user started (Sec-Fetch-Site
  // none) with the session, and only the Home Screen app is
  // navigator.standalone, so a tab, a link followed and the shell's own
  // way back to / (same-origin) are never marked: no loop, and the online
  // list stays a tap away from the shell.
  function oldIcon(marked, standalone) { return marked === true && standalone === true; }

  var api = { create: create, syncer: syncer, oldIcon: oldIcon };
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
    return;
  }
  (root.Pneu = root.Pneu || {}).resume = api;
  // This runs in the head (after triage.js, which names the shell's
  // path), before the body is parsed and before any handler is on the
  // page, so no finger is on it: the launch replaces itself with the
  // shell's.
  var el = root.document && root.document.documentElement;
  var tri = root.Pneu.triage;
  if (el && tri && oldIcon(el.hasAttribute('data-launch'), root.navigator && root.navigator.standalone)) {
    root.location.replace(tri.SHELL_PATH);
  }
})(this);

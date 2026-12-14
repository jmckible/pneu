// The local inbox's shell (docs/phone-local.md, "The design" and "As
// built: 1b"). Mail-free: it says whether pneu is installed on this phone
// and links the inbox. Nothing is stored yet.
//
// A worker can't see where a navigation came from, so the shell does the
// part of admission the server did: it admits only the Home Screen app
// (navigator.standalone) with no referrer or its own origin's, and reads
// nothing from the URL's query or fragment. A launch it doesn't admit
// gets nothing from this script: no line, no worker check, no
// registration, and never a redirect. The document's static fallback, a
// link to /, stands. The worker may have answered this launch without
// the server seeing it, so sending it on to / by script would turn a
// cross-site navigation into a same-origin one; the tap is what keeps
// Strict meaning something (docs/agents/phone.md).
//
// An admitted launch: the worker check (as notify.js and app.js do it),
// every registration that isn't exactly one of WORKER_PAIRS in every slot
// it has unregistered, before the shell registers its own and asks it to
// update. A new worker taking control reloads the page, never under a
// finger, so one version's document never runs another's files.
(function () {
  'use strict';

  // The phone origin's two workers, [script, scope]: the push worker's
  // and the shell's. notify.js and app.js carry the same line, and a Go
  // test fails if the three differ.
  var WORKER_PAIRS = [['/phone/push/worker.js', '/phone/push/'], ['/phone/app/worker.js', '/phone/app/']];
  var SHELL_WORKER = WORKER_PAIRS[1];

  var origin = location.origin;

  function admitted() {
    if (navigator.standalone !== true) return false;
    var ref = document.referrer;
    if (ref === '') return true;
    try { return new URL(ref).origin === origin; } catch (e) { return false; }
  }
  if (!admitted()) return;
  // This script blocks the parser in the head, so the mark is on the root
  // before the body is parsed: shell.css shows main and hides the
  // fallback from it, with no frame of either drawn first.
  document.documentElement.setAttribute('data-admitted', '');

  var sw = navigator.serviceWorker || null;
  var served = !!(sw && sw.controller);

  // allowed: r is one of the pairs, its scope and every populated slot's
  // script exactly that pair's; a registration with no worker isn't.
  function allowed(r) {
    var scripts = ['active', 'waiting', 'installing'].map(function (k) { return r[k]; }).filter(Boolean)
      .map(function (w) { return typeof w.scriptURL === 'string' ? w.scriptURL : ''; });
    return scripts.length > 0 && WORKER_PAIRS.some(function (p) {
      return r.scope === origin + p[1] && scripts.every(function (s) { return s === origin + p[0]; });
    });
  }

  // police unregisters every registration but the allowed ones, one at a
  // time, each awaited.
  function police() {
    return sw.getRegistrations().then(function (regs) {
      return (regs || []).filter(function (r) { return !allowed(r); }).reduce(function (p, r) {
        return p.then(function () { return r.unregister(); }).catch(function () { /* the next launch tries again */ });
      }, Promise.resolve());
    });
  }

  // A new controller reloads the page, once, and only with no finger
  // down: a touch in progress waits for its end.
  var fingers = 0, pending = false, reloading = false;
  function reload() {
    if (!pending || fingers > 0 || reloading) return;
    reloading = true;
    location.reload();
  }
  function touches(e) {
    fingers = e.touches ? e.touches.length : 0;
    reload();
  }
  ['touchstart', 'touchend', 'touchcancel'].forEach(function (t) {
    window.addEventListener(t, touches, { capture: true, passive: true });
  });

  if (sw && typeof sw.getRegistrations === 'function') {
    var had = served;
    sw.addEventListener('controllerchange', function () {
      // A page the server answered, taken by its first worker, keeps its
      // document: usually the same shell, but a server restarted on a new
      // build in between leaves this older page until the next navigation.
      if (!had) { had = true; return; }
      pending = true;
      reload();
    });
    police().then(function () {
      return sw.register(SHELL_WORKER[0], { scope: SHELL_WORKER[1], updateViaCache: 'none' });
    }).then(function (reg) {
      return reg.update();
    }).catch(function () { /* the next launch tries again */ });
  }

  function show() {
    document.getElementById('launch').textContent = served
      ? 'pneu is installed on this phone. Nothing is saved on it yet.'
      : 'pneu is not installed on this phone yet. Nothing is saved on it yet.';
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', show);
  else show();
})();

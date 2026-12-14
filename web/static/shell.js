// The local inbox's shell (docs/phone-local.md, "The design" and "As
// built: 1b"). Mail-free: it says whether this launch came from the phone
// and links the inbox. Nothing is stored yet.
//
// A worker can't see where a navigation came from, so the shell does the
// part of admission the server did: it shows itself only as the Home
// Screen app (navigator.standalone) with no referrer or its own origin's,
// and reads nothing from the URL's query or fragment. Otherwise it goes to
// /, which the server admits or refuses as today.
//
// Then the worker check (as notify.js and app.js do it): every
// registration that isn't exactly one of WORKER_PAIRS in every slot it
// has is unregistered, before the shell registers its own and asks it to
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
  if (!admitted()) {
    location.replace('/');
    return;
  }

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
      // The first worker taking an uncontrolled page serves the same shell.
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
    document.getElementById('launch').textContent = (served
      ? 'This launch came from the phone.'
      : 'This launch came from the server.') + ' Nothing is saved on this phone yet.';
    document.querySelector('main').hidden = false;
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', show);
  else show();
})();

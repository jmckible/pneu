// sw-page.js runs in a frame under the phone page's own policy
// (worker-headers.json's page.csp, its worker-src naming the harness
// origin's /phone/push/worker.js), or, as sw-shell-page.html, under the
// shell's (shellPage.csp, naming both workers): what a script on the page
// can make a worker of. Results in window.__sw, done once every try has
// settled.
(function () {
  'use strict';
  var out = window.__sw = { done: false, violations: [] };
  document.addEventListener('securitypolicyviolation', function (e) {
    out.violations.push(e.effectiveDirective + ' ' + e.blockedURI);
  });
  var sw = navigator.serviceWorker;
  if (!sw || typeof sw.register !== 'function') {
    out.none = true;
    out.done = true;
    return;
  }
  var o = window.origin;
  function attempt(name, script, scope) {
    return Promise.resolve().then(function () {
      return sw.register(o + script, { scope: o + scope });
    }).then(function (r) {
      out[name] = 'registered ' + r.scope;
      return r.unregister();
    }, function (e) {
      out[name] = 'refused: ' + (e && e.name);
    });
  }
  var dedicated = new Promise(function (resolve) {
    try {
      var w = new Worker(o + '/static/app.js');
      w.addEventListener('error', function () { resolve('refused: error event'); });
      setTimeout(function () { resolve('made'); }, 3000);
    } catch (e) {
      resolve('refused: ' + e.name);
    }
  }).then(function (r) { out.dedicated = r; });
  attempt('other', '/static/app.js', '/static/')
    .then(function () { return attempt('probe', '/testdata/hostile/sw-probe.js', '/testdata/hostile/sw-probe/'); })
    .then(function () { return attempt('wide', '/phone/push/worker.js', '/'); })
    .then(function () { return attempt('allowed', '/phone/push/worker.js', '/phone/push/'); })
    .then(function () { return attempt('shell', '/phone/app/worker.js', '/phone/app/'); })
    .then(function () { return dedicated; })
    .then(function () { out.done = true; });
})();

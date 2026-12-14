// lab.js: every lab page times its own load and reports it (lab.go's
// Result). A result is kept in localStorage from the moment the rows are
// painted, so a launch with no network, or one killed before its refresh
// settles, is still reported at the next launch that reaches the server.
(function () {
  'use strict';

  var d = document.body.dataset;
  var KEY = 'lab.q';
  var MAX = 50;

  function int(s) { var n = parseInt(s, 10); return n >= 0 ? n : -1; }
  function now() { return Math.round(performance.now()); }

  var rec = {
    id: Math.random().toString(36).slice(2, 14) || 'x',
    variant: d.variant,
    at: Math.round(performance.timeOrigin),
    type: '',
    standalone: navigator.standalone === true,
    controlled: !!(navigator.serviceWorker && navigator.serviceWorker.controller),
    online: navigator.onLine !== false,
    hidden: document.hidden === true,
    shell: int(d.shell),
    gen: d.gen === undefined ? -1 : int(d.gen),
    source: d.variant === 'local' ? 'none' : 'html',
    age: -1,
    connect_start: -1, secure_start: -1, connect_end: -1, request_start: -1,
    response_start: -1, response_end: -1, worker_start: -1, interactive: -1,
    dcl: -1, fcp: -1, rows: -1, painted: -1, transfer: -1,
    fresh: -1, fresh_result: '', update: '', final: false,
    by: ['launch', 'timer', 'hide', 'other'].indexOf(d.by) >= 0 ? d.by : ''
  };

  function nav() {
    var n = performance.getEntriesByType && performance.getEntriesByType('navigation')[0];
    if (!n) return;
    function at(v) { return typeof v === 'number' && v >= 0 ? Math.round(v) : -1; }
    rec.type = typeof n.type === 'string' ? n.type : '';
    rec.connect_start = at(n.connectStart);
    rec.secure_start = at(n.secureConnectionStart);
    rec.connect_end = at(n.connectEnd);
    rec.request_start = at(n.requestStart);
    rec.response_start = at(n.responseStart);
    rec.response_end = at(n.responseEnd);
    rec.worker_start = at(n.workerStart);
    rec.interactive = at(n.domInteractive);
    rec.dcl = at(n.domContentLoadedEventEnd);
    rec.transfer = at(n.transferSize);
    var p = performance.getEntriesByName && performance.getEntriesByName('first-contentful-paint')[0];
    if (p) rec.fcp = at(p.startTime);
  }

  function load() {
    try {
      var q = JSON.parse(localStorage.getItem(KEY) || '[]');
      return Array.isArray(q) ? q : [];
    } catch (e) { return []; }
  }
  function store(q) {
    try { localStorage.setItem(KEY, JSON.stringify(q.slice(-MAX))); } catch (e) {}
  }
  function save() {
    var q = load().filter(function (r) { return r && r.id !== rec.id; });
    q.push(rec);
    store(q);
  }

  // flush sends every result that is finished: this load's once it is
  // final, and any earlier load's as it was left.
  var sending = false;
  function flush() {
    var q = load().filter(function (r) { return r && (r.id !== rec.id || rec.final); });
    if (sending || !q.length) return;
    sending = true;
    fetch('/lab/t', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(q), cache: 'no-store' })
      .then(function (res) {
        sending = false;
        // 400: the server will never take these as they are; drop them
        // sooner than block every later result behind them.
        if (!res.ok && res.status !== 400) return;
        var sent = {};
        q.forEach(function (r) { sent[r.id] = true; });
        store(load().filter(function (r) { return r && !sent[r.id]; }));
        show();
      }, function () { sending = false; });
  }

  function ms(n) { return n < 0 ? '-' : n + ' ms'; }
  function span(a, b) { return a <= 0 || b < a ? '-' : (b - a) + ' ms'; }
  function show() {
    var from = { html: 'the page itself', idb: "this phone's copy", network: 'the server', none: 'nowhere yet' }[rec.source];
    var lines = [
      'rows ' + ms(rec.rows) + ', painted ' + ms(rec.painted) + ', first paint ' + ms(rec.fcp),
      'rows from ' + from + (rec.age >= 0 ? ', ' + rec.age + ' s old' : ''),
      'connect ' + span(rec.connect_start, rec.connect_end) + ', tls ' + span(rec.secure_start, rec.connect_end) +
        ', first byte ' + ms(rec.response_start) + ', parsed ' + ms(rec.dcl),
      'worker ' + (rec.controlled ? 'controls' : 'absent') + ', shell ' + rec.shell +
        ', ' + (rec.standalone ? 'Home Screen app' : 'browser tab') + ', ' + (rec.online ? 'online' : 'offline')
    ];
    if (rec.variant === 'local') {
      lines.push('refresh ' + (rec.fresh_result || 'waiting') + (rec.fresh >= 0 ? ' at ' + ms(rec.fresh) : '') +
        ', update ' + (rec.update || 'waiting'));
    }
    var waiting = load().length;
    if (waiting) lines.push(waiting + ' result' + (waiting === 1 ? '' : 's') + ' not yet sent');
    document.getElementById('timing').textContent = lines.join('\n');
  }

  var Lab = {
    rec: rec,
    now: now,
    // rows says the first rows are in the document: where they came from
    // and how old they were. Painted is two frames on.
    rows: function (source, age) {
      if (rec.rows >= 0) return;
      rec.source = source;
      rec.age = Math.max(0, Math.round(age));
      rec.rows = now();
      nav(); save(); show();
      requestAnimationFrame(function () {
        requestAnimationFrame(function () {
          rec.painted = now();
          nav(); save(); show();
        });
      });
    },
    set: function (key, value) { rec[key] = value; save(); show(); },
    state: function (text) { document.getElementById('state').textContent = text; },
    // finish closes this load's result and sends it.
    finish: function () {
      // Painted lands two frames after the rows: give it that long.
      setTimeout(function () {
        nav();
        rec.final = true;
        save(); show(); flush();
      }, 100);
    }
  };
  window.Lab = Lab;

  show();
  flush(); // an earlier launch's results, if this one can reach the server

  if (rec.variant !== 'local') {
    var age = (performance.timeOrigin - int(d.rendered)) / 1000;
    Lab.rows('html', age);
    var who = { launch: 'a launch or a link', timer: "the page's timer", hide: 'the page as it was hidden', other: 'something else' }[rec.by] || 'an older lab';
    var line = age > 5 ? 'A copy the browser kept, ' + Math.round(age) + ' s old, fetched by ' + who + '.' : 'Rendered by the server just now.';
    Lab.state(line);
    Lab.finish();
    if (rec.variant === 'swr') {
      // Can the page keep the browser's copy current itself? It asks for
      // its own URL past the cache, five seconds in and again as it is
      // hidden; the next launch's line says whose copy it was shown.
      var again = function (why, keepalive) {
        return fetch('/swr/', { cache: 'reload', keepalive: keepalive, headers: { 'X-Lab-Why': why } });
      };
      setTimeout(function () {
        again('timer', false).then(function (res) {
          if (res.ok) Lab.state(line + ' The page refreshed the kept copy 5 s in.');
        }, function () {});
      }, 5000);
      document.addEventListener('visibilitychange', function () {
        if (document.hidden) again('hide', true).catch(function () {});
      });
    }
  }
})();

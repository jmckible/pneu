// notify.js — the phone's notifications (docs/phone.md, "The service
// worker" and "As built: step 5a"). Only the phone's page loads it
// (base.html); the desk never does, and its page unregisters every
// service worker it finds (app.js).
//
// The phone's origin has two workers, WORKER_PAIRS: the push worker and
// the local inbox's shell's (docs/phone-local.md, "As built: 1b"). A
// phone page carries the push pair (body data-worker, data-worker-scope),
// which says it is one. Each time it opens it unregisters any
// registration that isn't exactly one of the two pairs, and says so on
// the sync line; asks the push one to update; and hands the server the
// subscription its browser holds, if any (the same one is nothing new to
// the server). The shell's registration is the shell's to update. Turning notifications on happens only from a tap:
// iOS lets only a tap ask for the permission. The server never learns
// more than the subscription itself, and the page never shows its
// endpoint.
//
// The pure half (stray, view, b64) runs under node (web/notify.test.js);
// start and the sheet's wiring are the browser's.
(function (root) {
  'use strict';

  // The phone origin's two workers, [script, scope]: the push worker's
  // and the shell's. app.js and shell.js carry the same line, and a Go
  // test fails if the three differ.
  var WORKER_PAIRS = [['/phone/push/worker.js', '/phone/push/'], ['/phone/app/worker.js', '/phone/app/']];

  // scriptsOf is every script a registration runs or is about to: one
  // for each of its populated slots ('' for a slot without a URL).
  function scriptsOf(r) {
    var out = [];
    ['active', 'waiting', 'installing'].forEach(function (k) {
      var w = r && r[k];
      if (w) out.push(typeof w.scriptURL === 'string' ? w.scriptURL : '');
    });
    return out;
  }

  // stray is every registration that isn't exactly one allowed pair's
  // script at that pair's scope (allowed: a list of {script, scope}, both
  // absolute URLs) in every slot, a waiting or installing worker as much
  // as the active one; one with no worker at all, and with no allowed
  // pairs (a page that carries none) every one.
  function stray(regs, allowed) {
    var pairs = Array.isArray(allowed) ? allowed.filter(function (p) { return p && p.script && p.scope; }) : [];
    return (regs || []).filter(function (r) {
      var scripts = scriptsOf(r);
      return !scripts.length || !pairs.some(function (p) {
        return r.scope === p.scope && scripts.every(function (s) { return s === p.script; });
      });
    });
  }

  // b64 is bytes as base64url, unpadded; unb64 the reverse (null if it
  // isn't base64url).
  function b64(buf) {
    var bytes = new Uint8Array(buf);
    var s = '';
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  function unb64(s) {
    if (typeof s !== 'string' || !/^[A-Za-z0-9_-]*$/.test(s)) return null;
    var t = s.replace(/-/g, '+').replace(/_/g, '/');
    while (t.length % 4) t += '=';
    var bin;
    try { bin = atob(t); } catch (e) { return null; }
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  // waitText is the sheet's words for a new subscription refused for
  // wait seconds: the gap after the last one, or the day's cap.
  function waitText(wait) {
    if (!(wait > 0)) return '';
    if (wait <= 120) return 'Too soon after the last one: try again in ' + Math.ceil(wait) + ' s.';
    return 'Too many new subscriptions today: try again in about ' + Math.min(Math.ceil(wait / 3600), 24) + ' h.';
  }

  var NAME_RE = /^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$/;

  // view is what the sheet shows for the server's view v and the page's
  // own situation o:
  //   o.supported  the browser can take a push subscription here
  //   o.denied     the permission was refused
  //   o.hasSub     the browser holds a subscription (null: not known yet)
  //   o.busy       a step is under way (its words)
  //   o.problem    the last step's failure, in words
  // It answers { text, cmd, act, label, short }: the sentence, a command
  // to run at the server ('' for none), the one button's action ('' for
  // none: on | off | again | finish) and label, and the views item's word.
  function view(v, o) {
    o = o || {};
    var name = v && typeof v.name === 'string' && NAME_RE.test(v.name) ? v.name : '<name>';
    var st = v && v.state;
    var out = { text: '', cmd: '', act: '', label: '', short: '' };
    function act(a) {
      out.act = a;
      out.label = { on: 'Turn on notifications', off: 'Turn notifications off', again: 'Set up again', finish: 'Finish turning on' }[a];
    }
    if (o.busy) { out.text = o.busy; return out; }
    if (!o.supported) {
      out.text = "Notifications need pneu opened from its Home Screen icon, on iOS 16.4 or later; this window can't take them.";
      return out;
    }
    if (o.denied) {
      out.text = 'Notifications for pneu are turned off in Settings, Notifications, pneu. Allow them there, then turn them on here.';
      out.short = 'Off';
      return out;
    }
    if (o.finish) {
      out.text = 'Allowed. One more tap subscribes this phone.';
      act('finish');
      return out;
    }
    var problem = o.problem ? o.problem + ' ' : '';
    switch (st) {
      case 'waiting':
        if (o.hasSub === false) break;
        out.text = problem + (v.sent === 'sent'
          ? 'Waiting for confirmation. A notification on this phone shows a six-digit number; type it at the server after running:'
          : 'Waiting: a notification with a six-digit number is on its way to this phone. At the server, run:');
        out.cmd = 'pneu phone confirm ' + name;
        out.short = 'Waiting';
        act('off');
        return out;
      case 'on':
        if (o.hasSub === false) break;
        out.text = problem + "On: this phone is confirmed for pneu's notifications. To send it a test, run at the server:";
        out.cmd = 'pneu phone test ' + name;
        out.short = 'On';
        act('off');
        return out;
      case 'broken':
        out.text = problem + "Broken: the push service didn't take this phone's subscription, or its number couldn't be sent. Setting up again makes a new one.";
        out.short = 'Broken';
        act('again');
        return out;
      case 'unavailable':
        out.text = problem + "The server can't take notifications right now; its log says why.";
        return out;
      case 'off':
        out.text = problem + 'Off. Turning them on asks this phone for permission, then sends it a number to confirm at the server.';
        out.short = 'Off';
        act('on');
        return out;
      default:
        out.text = problem || 'Asking the server…';
        return out;
    }
    // The server holds a subscription this browser no longer has (its
    // storage was cleared, or the app reinstalled).
    out.text = problem + 'This phone no longer holds its subscription. Turn notifications on to set it up again.';
    out.short = 'Off';
    act('on');
    return out;
  }

  var N = { stray: stray, view: view, b64: b64, unb64: unb64, scriptsOf: scriptsOf, waitText: waitText, pairs: WORKER_PAIRS };

  if (typeof module === 'object' && module.exports) {
    module.exports = N;
    return;
  }

  // ---- the browser's half --------------------------------------------------

  var ACTIVATE_MS = 10000;
  var sw = root.navigator && root.navigator.serviceWorker;
  var state = null;      // the server's last view
  var opts = { supported: false, hasSub: null };
  var reg = null;        // the push worker's registration, once found or made
  var policy = null;     // the worker's answer to the policy probe
  var listeners = [];

  function supported() {
    return !!(sw && root.PushManager && root.Notification && typeof sw.register === 'function');
  }

  // allowed is the two pairs as absolute URLs, the push worker's first,
  // on a page that carries the push pair; null on any other.
  function allowed() {
    var d = document.body.dataset;
    if (d.worker !== WORKER_PAIRS[0][0] || d.workerScope !== WORKER_PAIRS[0][1]) return null;
    // The document's own origin (a srcdoc frame's location says about:srcdoc).
    var o = root.origin || location.origin;
    return WORKER_PAIRS.map(function (p) { return { script: new URL(p[0], o).href, scope: new URL(p[1], o).href }; });
  }

  function changed() {
    listeners.forEach(function (f) { try { f(); } catch (e) { /* one listener's failure isn't the sheet's */ } });
  }

  function current() {
    var o = Object.assign({}, opts);
    o.supported = supported();
    o.denied = o.supported && root.Notification.permission === 'denied';
    var v = view(state, o);
    if (policy === false) v.text += ' Warning: the worker runs without its own policy.';
    return v;
  }

  function answer(r) {
    return r.json().then(function (v) {
      if (v && typeof v.state === 'string') state = v;
      if (r.status === 429 && v && v.wait > 0) opts.problem = waitText(v.wait);
      else if (r.status === 409) opts.problem = 'The server has a new key.';
      else if (r.status === 400) opts.problem = "The server didn't take this phone's subscription.";
      else if (!r.ok) opts.problem = "The server couldn't take it.";
      return v;
    });
  }

  function fetchState() {
    return fetch('/phone/notify/state', { credentials: 'same-origin', cache: 'no-store' }).then(answer)
      .catch(function () { opts.problem = "Couldn't reach the server."; })
      .then(changed);
  }

  function clearBadge() {
    if (root.navigator && typeof root.navigator.clearAppBadge === 'function') {
      root.navigator.clearAppBadge().catch(function () { /* the badge is a hint */ });
    }
  }

  // returned runs each time the page comes back to the front (its
  // stream's hello, app.js) and as the sheet opens. An installed app
  // that comes back isn't loaded again, and the answer can have changed
  // at the server's terminal while it sat behind: a number confirmed, a
  // phone reset. The badge is the page's to clear. A failure says
  // nothing (the stream's own line does), and nothing is asked while a
  // step of the page's own is under way: its answer is the newer one.
  function returned() {
    clearBadge();
    if (opts.busy) return;
    fetch('/phone/notify/state', { credentials: 'same-origin', cache: 'no-store' }).then(function (r) {
      return r.ok ? r.json() : null;
    }).then(function (v) {
      if (!v || typeof v.state !== 'string' || opts.busy) return;
      state = v;
      changed();
    }).catch(function () { /* the next return asks again */ });
  }

  // post hands the server sub (ask: open, as the page opens; tap, the
  // user's Turn on).
  function post(sub, ask) {
    var k = sub.toJSON().keys || {};
    var key = sub.options && sub.options.applicationServerKey ? b64(sub.options.applicationServerKey) : '';
    var body = new URLSearchParams({ endpoint: sub.endpoint, p256dh: k.p256dh || '', auth: k.auth || '', key: key, ask: ask });
    return fetch('/phone/notify/subscribe', { method: 'POST', credentials: 'same-origin', body: body }).then(answer)
      .catch(function () { opts.problem = "Couldn't reach the server."; });
  }

  // activated resolves once r has an active worker.
  function activated(r) {
    if (r.active) return Promise.resolve(r);
    return new Promise(function (resolve, reject) {
      var w = r.installing || r.waiting;
      var t = setTimeout(function () { reject(new Error('the worker never started')); }, ACTIVATE_MS);
      if (!w) { clearTimeout(t); reject(new Error('no worker')); return; }
      w.addEventListener('statechange', function () {
        if (w.state === 'activated') { clearTimeout(t); resolve(r); }
        if (w.state === 'redundant') { clearTimeout(t); reject(new Error('the worker was discarded')); }
      });
    });
  }

  function probe(r) {
    if (!r || !r.active || typeof r.active.postMessage !== 'function') return;
    try { r.active.postMessage({ probe: 'policy' }); } catch (e) { /* no answer: nothing said */ }
  }

  function subscribe(r) {
    var key = state && unb64(state.key);
    if (!key || key.length !== 65) {
      opts.problem = "The server didn't give its key.";
      return Promise.resolve();
    }
    return r.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key }).then(function (sub) {
      opts.hasSub = true;
      opts.finish = false;
      return post(sub, 'tap');
    }, function (e) {
      if (e && e.name === 'NotAllowedError' && root.Notification.permission === 'granted') {
        opts.finish = true; // a step outside the tap: one more tap does it
        return;
      }
      opts.problem = "This phone wouldn't subscribe (" + ((e && e.name) || 'error') + ').';
    });
  }

  function step(words, p) {
    opts.busy = words;
    opts.problem = '';
    changed();
    return p.catch(function (e) { opts.problem = "Couldn't finish: " + ((e && e.message) || 'error') + '.'; })
      .then(function () { opts.busy = ''; changed(); });
  }

  // on runs inside the tap: the permission prompt and the registration
  // start before any wait.
  function on() {
    var a = allowed();
    if (!supported() || !a) return;
    var perm = root.Notification.requestPermission();
    var made = sw.register(a[0].script, { scope: a[0].scope, updateViaCache: 'none' });
    step('Turning on…', Promise.all([perm, made]).then(function (got) {
      if (got[0] !== 'granted') { changed(); return; }
      reg = got[1];
      return activated(reg).then(function (r) {
        probe(r);
        return r.pushManager.getSubscription().then(function (old) {
          // One made under another key won't take this one's; a new
          // subscription is made in its place.
          if (old && (!state || !old.options || !old.options.applicationServerKey || b64(old.options.applicationServerKey) !== state.key)) {
            return old.unsubscribe().then(function () { return subscribe(r); });
          }
          return old ? post(old, 'tap') : subscribe(r);
        });
      });
    }));
  }

  function finish() {
    if (!reg) return;
    step('Turning on…', subscribe(reg));
  }

  function again() {
    if (!reg) { on(); return; }
    var perm = root.Notification.requestPermission();
    step('Setting up again…', Promise.all([perm, reg.pushManager.getSubscription()]).then(function (got) {
      if (got[0] !== 'granted') return;
      return (got[1] ? got[1].unsubscribe() : Promise.resolve()).then(function () { return subscribe(reg); });
    }));
  }

  function off() {
    step('Turning off…', (reg ? reg.pushManager.getSubscription() : Promise.resolve(null)).then(function (sub) {
      return sub ? sub.unsubscribe() : true;
    }).then(function () {
      return reg ? reg.unregister() : true;
    }).then(function () {
      reg = null;
      opts.hasSub = false;
      return fetch('/phone/notify/unsubscribe', { method: 'POST', credentials: 'same-origin' }).then(answer);
    }));
  }

  // start runs as the page opens: the scoped tripwire, then the push
  // registration's update and the subscription it holds handed over. The
  // shell's registration is left as it is.
  // onStray hears, once they have answered, how many stray registrations
  // were removed and how many weren't ({removed, failed}).
  function start(onStray) {
    clearBadge();
    if (!sw || typeof sw.getRegistrations !== 'function') { fetchState(); return; }
    sw.addEventListener('message', function (e) {
      if (e.data && e.data.probe === 'policy' && typeof e.data.applied === 'boolean') {
        policy = e.data.applied;
        changed();
      }
    });
    if (typeof sw.startMessages === 'function') sw.startMessages();
    var a = allowed(), all = [], out = [];
    sw.getRegistrations().then(function (regs) {
      all = regs || [];
      out = stray(all, a);
      if (out.length) return root.Pneu.link.unregisterAll(out).then(onStray);
    }).then(function () {
      reg = all.filter(function (r) { return out.indexOf(r) < 0 && r.scope === a[0].scope; })[0] || null;
      if (!reg) { opts.hasSub = false; return fetchState(); }
      reg.update().catch(function () { /* the next open tries again */ });
      probe(reg);
      return reg.pushManager.getSubscription().then(function (sub) {
        opts.hasSub = !!sub;
        return sub ? post(sub, 'open').then(changed) : fetchState();
      });
    }, function () { fetchState(); });
  }

  // run is the sheet's button.
  function run(what) {
    if (what === 'on') on();
    else if (what === 'off') off();
    else if (what === 'again') again();
    else if (what === 'finish') finish();
  }

  N.start = start;
  N.run = run;
  N.current = current;
  N.refresh = fetchState;
  N.returned = returned;
  N.listen = function (f) { listeners.push(f); };
  (root.Pneu = root.Pneu || {}).notify = N;
})(typeof window !== 'undefined' ? window : this);

// Injected by scripts/shellworker.mjs and .py into every new document,
// before its scripts. The recorders for TestShellWorkerBrowser:
// window.__slide, the view transition the page was last revealed with,
// undefined until it is revealed, which can be after its load;
// window.__swCalls, each service worker call a script makes, by name, so
// the test can see that a launch the shell doesn't admit registers,
// polices and updates nothing; and, on the shell's page alone,
// window.__shellLog, every state of the list a frame could have drawn:
// each change to its rows, to data-copy or to the line, as
// {copy, line, subjects, rows (each row's classes), at (performance.now())},
// so what was drawn is judged over the whole launch, not only its end.
// A mutation observer's callback runs before the next frame, so no drawn
// state goes unrecorded. On that page too, window.__asked, each fetch a
// script makes, as it makes it: {path, out (not answered yet), over (made
// while another for that path was), status, bytes, whole (how much of a
// snapshot's body its reader has been given, and whether to its end)}; and
// window.__work(), how many of its store's opens and transactions and of
// its digests aren't over.
(() => {
  const calls = [];
  Object.defineProperty(window, '__swCalls', { value: calls });
  const wrap = (proto, names) => {
    if (!proto) return;
    for (const k of names) {
      const f = proto[k];
      if (typeof f !== 'function') continue;
      proto[k] = function (...args) { calls.push(k); return f.apply(this, args); };
    }
  };
  wrap(window.ServiceWorkerContainer && ServiceWorkerContainer.prototype, ['register', 'getRegistration', 'getRegistrations']);
  wrap(window.ServiceWorkerRegistration && ServiceWorkerRegistration.prototype, ['unregister', 'update']);

  // A slow engine gives the page come to no transition (docs/agents/tests.md).
  // In a navigation the test watches (test-swap, shellbrowser_test.go
  // sliding) the page's own handler, which runs after this one on the same
  // event, then gets a stand-in to type, in the state of a transition the
  // engine skipped: ready rejected, finished resolved.
  const watched = () => { try { return !!sessionStorage.getItem('test-swap'); } catch { return false; } };
  addEventListener('pagereveal', (e) => {
    if (!e.viewTransition && watched()) {
      const ready = Promise.reject(new DOMException('no transition was given', 'AbortError'));
      ready.catch(() => {});
      Object.defineProperty(e, 'viewTransition', { value: { types: new Set(), ready, finished: Promise.resolve(), skipTransition() {} } });
    }
    window.__slide = e.viewTransition;
    // window.__turn, the words touch.js turn laid over the heading, from
    // the mutation that says so: they are gone again within a second.
    new MutationObserver(() => {
      const roll = document.querySelector('h1 > .roll');
      if (roll) window.__turn = Array.from(roll.children, (w) => w.textContent);
    }).observe(document.documentElement, { attributes: true, attributeFilter: ['data-switch'] });
  });

  if (location.pathname !== '/phone/app/') return;
  const log = [];
  Object.defineProperty(window, '__shellLog', { value: log });
  let last = '';
  const note = () => {
    const root = document.documentElement, rows = document.getElementById('rows'), line = document.getElementById('launch');
    const e = {
      copy: (root && root.getAttribute('data-copy')) || '',
      line: line ? line.textContent : '',
      subjects: rows ? Array.from(rows.querySelectorAll('li.row .subject'), (s) => s.textContent) : [],
      rows: rows ? Array.from(rows.querySelectorAll('li.row'), (r) => r.className) : [],
    };
    const k = JSON.stringify([e.copy, e.line, e.subjects, e.rows]);
    if (k === last) return;
    last = k;
    e.at = performance.now();
    log.push(e);
  };
  new MutationObserver(note).observe(document, { subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['data-copy', 'class'] });

  const asked = [];
  Object.defineProperty(window, '__asked', { value: asked });
  const send = window.fetch;
  window.fetch = function (input, ...rest) {
    const path = new URL(input instanceof Request ? input.url : input, location.href).pathname;
    const e = { path, out: true, over: asked.some((x) => x.path === path && x.out), status: 0, bytes: 0, whole: false };
    asked.push(e);
    const p = send.call(this, input, ...rest);
    // Ahead of the caller's own then.
    p.then((res) => {
      e.out = false;
      e.status = res.status;
      if (path !== '/phone/snapshot' || !res.body) return;
      const body = res.body, open = body.getReader;
      body.getReader = function (...args) {
        const reader = open.apply(body, args), read = reader.read;
        reader.read = () => read.call(reader).then((got) => {
          if (got.done) e.whole = true;
          else e.bytes += got.value.byteLength;
          return got;
        });
        return reader;
      };
    }, () => { e.out = false; });
    return p;
  };

  let work = 0;
  Object.defineProperty(window, '__work', { value: () => work });
  const begun = new WeakSet();
  const end = (target) => { if (begun.delete(target)) work--; };
  const ends = (target, ...types) => {
    begun.add(target);
    work++;
    for (const t of types) target.addEventListener(t, () => end(target));
    return target;
  };
  const open = IDBFactory.prototype.open, transaction = IDBDatabase.prototype.transaction, abort = IDBTransaction.prototype.abort, digest = SubtleCrypto.prototype.digest;
  IDBFactory.prototype.open = function (...args) { return ends(open.apply(this, args), 'success', 'error'); };
  IDBDatabase.prototype.transaction = function (...args) { return ends(transaction.apply(this, args), 'complete', 'abort'); };
  // Over at the call: with only its events counted, WebKit left one that
  // was aborted behind another's lock, its database closed, never over.
  IDBTransaction.prototype.abort = function () { abort.call(this); end(this); };
  SubtleCrypto.prototype.digest = function (...args) {
    const p = digest.apply(this, args), over = () => { work--; };
    work++;
    p.then(over, over);
    return p;
  };
})();
